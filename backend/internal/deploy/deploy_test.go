package deploy

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/psg1g/dockerweb/backend/internal/sshpool"
	"github.com/psg1g/dockerweb/backend/internal/validate"
)

// ---------- помощники для сборки тестовых архивов ----------

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	return b.Bytes()
}

func makeTarGz(t *testing.T, hdrs []*tar.Header, bodies []string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for i, h := range hdrs {
		h.Size = int64(len(bodies[i]))
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(bodies[i]))
	}
	_ = tw.Close()
	_ = gz.Close()
	return b.Bytes()
}

// readTar разбирает результат WriteTar в карту «имя → содержимое».
func readTar(t *testing.T, p *Plan) map[string]string {
	t.Helper()
	var b bytes.Buffer
	if err := p.WriteTar(&b); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	tr := tar.NewReader(&b)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = string(body)
	}
}

// ---------- архивы ----------

func TestPrepareStripsSingleTopFolder(t *testing.T) {
	z := makeZip(t, map[string]string{"app-main/Dockerfile": "FROM alpine", "app-main/src/run.sh": "echo hi"})
	p, err := Prepare("app-main.zip", z, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if p.Prefix != "app-main" || p.Files != 2 {
		t.Fatalf("план: %+v", p)
	}
	got := readTar(t, p)
	if got["Dockerfile"] != "FROM alpine" || got["src/run.sh"] != "echo hi" {
		t.Fatalf("после снятия папки: %v", got)
	}
}

func TestPrepareKeepsRootWhenFilesAtTop(t *testing.T) {
	z := makeZip(t, map[string]string{"Dockerfile": "FROM alpine", "src/a.txt": "a"})
	p, err := Prepare("x.zip", z, 1<<20)
	if err != nil || p.Prefix != "" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestPrepareTarGzSkipsSymlinks(t *testing.T) {
	data := makeTarGz(t,
		[]*tar.Header{
			{Name: "proj/Dockerfile", Typeflag: tar.TypeReg, Mode: 0o644},
			{Name: "proj/run.sh", Typeflag: tar.TypeReg, Mode: 0o755},
			{Name: "proj/evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		},
		[]string{"FROM alpine", "#!/bin/sh", ""})
	p, err := Prepare("proj.tar.gz", data, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if p.Skipped != 1 || p.Files != 2 {
		t.Fatalf("ссылка должна быть пропущена: %+v", p)
	}
	var b bytes.Buffer
	_ = p.WriteTar(&b)
	tr := tar.NewReader(&b)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Name == "evil" {
			t.Fatal("симлинк попал в итоговый tar")
		}
		if h.Name == "run.sh" && h.Mode != 0o755 {
			t.Fatalf("исполняемый бит должен сохраниться: %o", h.Mode)
		}
		if h.Name == "Dockerfile" && h.Mode != 0o644 {
			t.Fatalf("права обычного файла: %o", h.Mode)
		}
	}
}

func TestPrepareRejectsTraversalAndBadInput(t *testing.T) {
	for _, name := range []string{"../evil.txt", "a/../../evil.txt", `..\win.txt`} {
		_, err := Prepare("x.zip", makeZip(t, map[string]string{name: "x"}), 1<<20)
		if !errors.Is(err, ErrArchive) {
			t.Fatalf("%q: ожидали ErrArchive, получили %v", name, err)
		}
	}
	if _, err := Prepare("x.zip", []byte("not a zip"), 1<<20); !errors.Is(err, ErrArchive) {
		t.Fatalf("битый zip: %v", err)
	}
	if _, err := Prepare("notes.txt", []byte("hi"), 1<<20); !errors.Is(err, ErrArchive) {
		t.Fatalf("неподдерживаемый файл: %v", err)
	}
	if _, err := Prepare("x.zip", makeZip(t, map[string]string{"a/": ""}), 1<<20); !errors.Is(err, ErrArchive) {
		t.Fatalf("архив без файлов: %v", err)
	}
}

func TestPrepareSizeLimit(t *testing.T) {
	z := makeZip(t, map[string]string{"big.bin": strings.Repeat("A", 4096)})
	if _, err := Prepare("x.zip", z, 1024); !errors.Is(err, ErrArchive) {
		t.Fatalf("превышение размера: %v", err)
	}
}

func TestSingleFiles(t *testing.T) {
	p, err := Prepare("Dockerfile", []byte("FROM alpine"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := readTar(t, p); got["Dockerfile"] != "FROM alpine" {
		t.Fatalf("%v", got)
	}
	if p, err = Prepare("docker-compose.yml", []byte("services: {}"), 1<<20); err != nil || p.Files != 1 {
		t.Fatalf("%+v %v", p, err)
	}
}

// ---------- сценарии развёртывания (с заглушкой сервера) ----------

type fakeRunner struct {
	cmds    []string
	uploads map[string]string // содержимое tar, отправленного на сервер (имя → тело)
	detect  string            // что вернёт определение типа проекта
	failOn  string            // команда с этой подстрокой завершится с кодом 1
	noGit   bool
}

func (f *fakeRunner) Exec(_ context.Context, cmd string) (sshpool.ExecResult, error) {
	f.cmds = append(f.cmds, cmd)
	switch {
	case strings.Contains(cmd, `printf %s "$HOME"`):
		return sshpool.ExecResult{Stdout: "/home/tester"}, nil
	case strings.Contains(cmd, "command -v git"):
		if f.noGit {
			return sshpool.ExecResult{ExitCode: 1}, nil
		}
		return sshpool.ExecResult{Stdout: "/usr/bin/git\n"}, nil
	case strings.Contains(cmd, "echo dockerfile"):
		return sshpool.ExecResult{Stdout: f.detect + "\n"}, nil
	case strings.Contains(cmd, "'run'"):
		return sshpool.ExecResult{Stdout: "0123456789abcdef0123\n"}, nil
	}
	return sshpool.ExecResult{}, nil
}
func (f *fakeRunner) Stream(context.Context, string, io.Writer) error { return nil }
func (f *fakeRunner) Run(_ context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	f.cmds = append(f.cmds, cmd)
	if stdin != nil {
		f.uploads = map[string]string{}
		tr := tar.NewReader(stdin)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			body, _ := io.ReadAll(tr)
			f.uploads[h.Name] = string(body)
		}
	}
	_, _ = out.Write([]byte("output of: " + cmd[:min(len(cmd), 30)] + "\n"))
	if f.failOn != "" && strings.Contains(cmd, f.failOn) {
		return 1, nil
	}
	return 0, nil
}

func (f *fakeRunner) joined() string { return strings.Join(f.cmds, "\n") }

func archiveReq(t *testing.T) Request {
	t.Helper()
	p, err := Prepare("proj.zip", makeZip(t, map[string]string{"proj/Dockerfile": "FROM alpine", "proj/app.txt": "hello"}), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return Request{Name: "myapp", Archive: p, Ports: []string{"8080:80"}, Env: []string{"A=b"}, Restart: "always", Replace: true}
}

func TestDeployDockerfileFlow(t *testing.T) {
	f := &fakeRunner{detect: "dockerfile"}
	var log bytes.Buffer
	res, err := Run(context.Background(), f, archiveReq(t), &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if res.Mode != "dockerfile" || res.Container != "myapp" || res.ID != "0123456789ab" || res.Dir != "/home/tester/dockerweb-deploy/myapp" {
		t.Fatalf("результат: %+v", res)
	}
	if f.uploads["Dockerfile"] != "FROM alpine" || f.uploads["app.txt"] != "hello" {
		t.Fatalf("на сервер ушёл не тот архив: %v", f.uploads)
	}
	j := f.joined()
	for _, want := range []string{
		`rm -rf -- '/home/tester/dockerweb-deploy/myapp'`,
		`tar -xf - -C '/home/tester/dockerweb-deploy/myapp'`,
		`docker build -t 'myapp:latest' .`,
		`docker rm -f -- 'myapp'`,
		`docker 'run' '-d' '--name' 'myapp' '--restart' 'always' '-p' '8080:80' '-e' 'A=b' 'myapp:latest'`,
	} {
		if !strings.Contains(j, want) {
			t.Errorf("нет команды %q в:\n%s", want, j)
		}
	}
	if !strings.Contains(log.String(), "✔ Готово") {
		t.Fatalf("лог: %s", log.String())
	}
}

func TestDeployComposeFlow(t *testing.T) {
	f := &fakeRunner{detect: "compose"}
	var log bytes.Buffer
	res, err := Run(context.Background(), f, archiveReq(t), &log)
	if err != nil || res.Mode != "compose" {
		t.Fatalf("%+v %v", res, err)
	}
	j := f.joined()
	if !strings.Contains(j, `docker compose -p 'myapp' up -d --build`) || strings.Contains(j, "'run'") {
		t.Fatalf("команды:\n%s", j)
	}
	if !strings.Contains(log.String(), "для compose не используются") {
		t.Fatalf("должно быть предупреждение про порты: %s", log.String())
	}
}

func TestDeployBuildFailureStopsBeforeRun(t *testing.T) {
	f := &fakeRunner{detect: "dockerfile", failOn: "docker build"}
	_, err := Run(context.Background(), f, archiveReq(t), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "сборка образа не удалась") {
		t.Fatalf("ошибка: %v", err)
	}
	if strings.Contains(f.joined(), "'run'") || strings.Contains(f.joined(), "docker rm -f") {
		t.Fatalf("после неудачной сборки старый контейнер трогать нельзя:\n%s", f.joined())
	}
}

func TestDeployNoDockerfile(t *testing.T) {
	f := &fakeRunner{detect: "none"}
	if _, err := Run(context.Background(), f, archiveReq(t), io.Discard); err == nil || !strings.Contains(err.Error(), "нет ни Dockerfile") {
		t.Fatalf("%v", err)
	}
}

func TestDeployGit(t *testing.T) {
	f := &fakeRunner{detect: "dockerfile"}
	req := Request{Name: "site", GitURL: "https://github.com/psg1g/dockerweb.git", GitBranch: "main", Replace: true}
	if _, err := Run(context.Background(), f, req, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := `GIT_TERMINAL_PROMPT=0 git 'clone' '--depth' '1' '--branch' 'main' '--' 'https://github.com/psg1g/dockerweb.git' '/home/tester/dockerweb-deploy/site'`
	if !strings.Contains(f.joined(), want) {
		t.Fatalf("команда clone:\n%s", f.joined())
	}
	f = &fakeRunner{noGit: true}
	if _, err := Run(context.Background(), f, req, io.Discard); err == nil || !strings.Contains(err.Error(), "не установлен git") {
		t.Fatalf("без git: %v", err)
	}
}

func TestValidateRejectsDangerousInput(t *testing.T) {
	ok := Request{Name: "good-name", GitURL: "https://github.com/u/r.git"}
	if err := Validate(ok); err != nil {
		t.Fatal(err)
	}
	bad := []Request{
		{Name: "Bad Name", GitURL: ok.GitURL},
		{Name: "a;rm -rf", GitURL: ok.GitURL},
		{Name: "../x", GitURL: ok.GitURL},
		{Name: "ok"},                                      // нет источника
		{Name: "ok", GitURL: "http://github.com/u/r.git"}, // не https
		{Name: "ok", GitURL: "ssh://git@github.com/u/r"},
		{Name: "ok", GitURL: "file:///etc"},
		{Name: "ok", GitURL: "ext::sh -c id"},
		{Name: "ok", GitURL: "https://x.com/a b"},
		{Name: "ok", GitURL: "https://x.com/a;id"},
		{Name: "ok", GitURL: "https://x.com/a/../b"},
		{Name: "ok", GitURL: "https://x.com/a?x=1"},
		{Name: "ok", GitURL: ok.GitURL, GitBranch: "--upload-pack=id"},
		{Name: "ok", GitURL: ok.GitURL, GitBranch: "a;b"},
		{Name: "ok", GitURL: ok.GitURL, Ports: []string{"abc"}},
		{Name: "ok", GitURL: ok.GitURL, Restart: "sometimes"},
	}
	for i, r := range bad {
		if err := Validate(r); !errors.Is(err, validate.ErrInvalid) {
			t.Errorf("#%d %+v: ожидали ErrInvalid, получили %v", i, r, err)
		}
	}
}
