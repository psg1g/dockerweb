package deploy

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

// localRunner выполняет команды в настоящем bash на этом компьютере и подменяет «сервер»:
// HOME указывает на временную папку, а docker и git — заглушки-скрипты. Так проверяется
// настоящая распаковка tar, переходы по папкам и кавычки в командах (без SSH и Docker).
type localRunner struct{ home, bin string }

func (l localRunner) env() []string {
	return append(os.Environ(), "HOME="+l.home, "PATH="+l.bin+":"+os.Getenv("PATH"))
}

func (l localRunner) Exec(ctx context.Context, cmd string) (sshpool.ExecResult, error) {
	c := exec.CommandContext(ctx, "bash", "-c", cmd)
	c.Env = l.env()
	var so, se bytes.Buffer
	c.Stdout, c.Stderr = &so, &se
	err := c.Run()
	res := sshpool.ExecResult{Stdout: so.String(), Stderr: se.String()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode, err = ee.ExitCode(), nil
	}
	return res, err
}
func (l localRunner) Stream(ctx context.Context, cmd string, w io.Writer) error {
	_, err := l.Run(ctx, cmd, nil, w)
	return err
}
func (l localRunner) Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	c := exec.CommandContext(ctx, "bash", "-c", cmd)
	c.Env, c.Stdin, c.Stdout, c.Stderr = l.env(), stdin, out, out
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}

func newLocal(t *testing.T) localRunner {
	t.Helper()
	for _, tool := range []string{"bash", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("нет %s", tool)
		}
	}
	root := t.TempDir()
	home, bin := filepath.Join(root, "home"), filepath.Join(root, "bin")
	_ = os.MkdirAll(home, 0o755)
	_ = os.MkdirAll(bin, 0o755)
	// Заглушка docker: записывает рабочую папку и аргументы (по одному на строку) в журнал.
	docker := "#!/bin/sh\n{ echo \"cwd=$(pwd)\"; echo \"ARGS:\"; printf '%s\\n' \"$@\"; echo ---; } >> \"$HOME/docker.log\"\n" +
		"[ \"$1\" = run ] && echo 0123456789abcdef0123\nexit 0\n"
	// Заглушка git: «клонирует» — создаёт папку с Dockerfile.
	git := "#!/bin/sh\nfor last; do :; done\nmkdir -p \"$last\" && echo 'FROM alpine' > \"$last/Dockerfile\"\n"
	for name, body := range map[string]string{"docker": docker, "git": git} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return localRunner{home: home, bin: bin}
}

func TestRealShellUploadAndDockerfileDeploy(t *testing.T) {
	l := newLocal(t)
	req := archiveReq(t) // zip: proj/Dockerfile + proj/app.txt, порты 8080:80, env A=b
	// Значение с кавычками и подстановками должно дойти до docker как одна строка.
	req.Env = []string{`MSG=it's $HOME $(touch ` + filepath.Join(l.home, "canary") + `) "q"`}
	var log bytes.Buffer
	res, err := Run(context.Background(), l, req, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	dir := filepath.Join(l.home, "dockerweb-deploy", "myapp")
	if res.Dir != dir {
		t.Fatalf("папка: %s", res.Dir)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "app.txt")); string(b) != "hello" {
		t.Fatalf("файл не распакован (общая папка proj должна быть снята): %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "proj")); err == nil {
		t.Fatal("папка proj не должна остаться")
	}
	if _, err := os.Stat(filepath.Join(l.home, "canary")); err == nil {
		t.Fatal("значение переменной выполнилось как команда!")
	}
	dl, _ := os.ReadFile(filepath.Join(l.home, "docker.log"))
	if !strings.Contains(string(dl), "cwd="+dir) || !strings.Contains(string(dl), "\nbuild\n-t\nmyapp:latest\n.\n") {
		t.Fatalf("сборка должна идти из папки проекта:\n%s", dl)
	}
	if !strings.Contains(string(dl), "\n-e\n"+req.Env[0]+"\n") {
		t.Fatalf("переменная должна прийти одним аргументом:\n%s", dl)
	}
	// Повторное развёртывание очищает папку: «лишних» старых файлов не остаётся.
	_ = os.WriteFile(filepath.Join(dir, "old.txt"), []byte("old"), 0o644)
	if _, err := Run(context.Background(), l, req, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); err == nil {
		t.Fatal("старые файлы должны удаляться при повторном развёртывании")
	}
}

func TestRealShellGitDeploy(t *testing.T) {
	l := newLocal(t)
	req := Request{Name: "site", GitURL: "https://example.com/u/site.git", Replace: true}
	var log bytes.Buffer
	if _, err := Run(context.Background(), l, req, &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if b, _ := os.ReadFile(filepath.Join(l.home, "dockerweb-deploy", "site", "Dockerfile")); !strings.Contains(string(b), "FROM") {
		t.Fatal("репозиторий не «склонирован» в папку проекта")
	}
}

func TestRealShellNoDockerfile(t *testing.T) {
	l := newLocal(t)
	p, err := Prepare("notes.zip", makeZip(t, map[string]string{"readme.md": "hi"}), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), l, Request{Name: "x", Archive: p}, io.Discard); err == nil || !strings.Contains(err.Error(), "нет ни Dockerfile") {
		t.Fatalf("%v", err)
	}
}
