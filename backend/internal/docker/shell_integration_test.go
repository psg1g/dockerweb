package docker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psg1g/dockerweb/backend/internal/sshpool"
)

// Эти тесты запускают команды в настоящей оболочке bash вместо SSH. Поддельный
// «docker» записывает аргументы, которые до него дошли. Так проверяется, что
// экранирование (shellquote) действительно защищает от подстановок в реальной
// оболочке, а не только в наших предположениях о ней.

type localRunner struct{ pathDir string }

func (l localRunner) Exec(ctx context.Context, command string) (sshpool.ExecResult, error) {
	c := exec.CommandContext(ctx, "bash", "-c", command)
	c.Env = append(os.Environ(), "PATH="+l.pathDir+":"+os.Getenv("PATH"))
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	res := sshpool.ExecResult{Stdout: out.String(), Stderr: errb.String()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return res, err
}
func (l localRunner) Stream(ctx context.Context, command string, w io.Writer) error {
	r, err := l.Exec(ctx, command)
	_, _ = w.Write([]byte(r.Stdout))
	return err
}

func fakeDocker(t *testing.T) (localRunner, string) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash не найден")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	script := "#!/bin/bash\nprintf '%s\\n' \"$@\" > " + log + "\necho fakeid123\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return localRunner{pathDir: dir}, log
}

func argv(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestRealShellPreservesTrickyValues(t *testing.T) {
	r, log := fakeDocker(t)
	canary := filepath.Join(t.TempDir(), "pwned")
	nasty := "MSG=it's $HOME `touch " + canary + "` $(touch " + canary + ") \"q\" ; touch " + canary

	id, err := New(r).RunContainer(context.Background(), RunOptions{
		Image: "nginx:alpine", Name: "web", Restart: "always",
		Ports: []string{"8080:80"}, Env: []string{nasty}, Volumes: []string{"data:/var/lib/x:ro"},
	})
	if err != nil || id != "fakeid123" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	want := []string{"run", "-d", "--name", "web", "--restart", "always", "-p", "8080:80", "-e", nasty, "-v", "data:/var/lib/x:ro", "nginx:alpine"}
	got := argv(t, log)
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("docker получил не то, что ожидалось:\n got  %q\n want %q", got, want)
	}
	if _, err := os.Stat(canary); err == nil {
		t.Fatal("значение переменной было выполнено как команда оболочки")
	}
}

func TestRealShellRejectsInjectionBeforeExec(t *testing.T) {
	r, log := fakeDocker(t)
	canary := filepath.Join(t.TempDir(), "pwned")
	s := New(r)
	ctx := context.Background()
	bad := "x; touch " + canary
	checks := []error{
		s.ContainerAction(ctx, bad, "stop"),
		s.ContainerAction(ctx, "web", "stop; touch "+canary),
		s.RemoveContainer(ctx, bad, true),
		s.RemoveVolume(ctx, bad, false),
		s.CreateVolume(ctx, bad),
		func() error { _, e := s.PullImage(ctx, bad); return e }(),
		s.RemoveImage(ctx, bad, false),
	}
	for i, err := range checks {
		if err == nil {
			t.Errorf("проверка %d: ожидалась ошибка валидации", i)
		}
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("docker не должен был вызываться")
	}
	if _, err := os.Stat(canary); err == nil {
		t.Fatal("внедрённая команда выполнилась")
	}
}

func TestRealShellLogsMergeStderr(t *testing.T) {
	r, _ := fakeDocker(t)
	out, err := New(r).Logs(context.Background(), "web", 50)
	if err != nil || !strings.Contains(out, "fakeid123") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}
