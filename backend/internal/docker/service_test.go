package docker

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/psg1g/dockerweb/backend/internal/sshpool"
	"github.com/psg1g/dockerweb/backend/internal/validate"
)

// fakeRunner запоминает команды и отдаёт заранее заданный ответ.
type fakeRunner struct {
	cmds []string
	res  sshpool.ExecResult
	err  error
}

func (f *fakeRunner) Exec(_ context.Context, cmd string) (sshpool.ExecResult, error) {
	f.cmds = append(f.cmds, cmd)
	return f.res, f.err
}
func (f *fakeRunner) Stream(_ context.Context, cmd string, _ io.Writer) error {
	f.cmds = append(f.cmds, cmd)
	return f.err
}

func TestListContainers(t *testing.T) {
	out := `{"ID":"abc123","Names":"web,alias","Image":"nginx:1.27","Command":"\"nginx -g 'daemon off;'\"","CreatedAt":"2025-01-01 10:00:00 +0000 UTC","Status":"Up 2 hours","State":"running","Ports":"0.0.0.0:8080->80/tcp","Mounts":"data","Networks":"bridge"}
{"ID":"def456","Names":"db","Image":"postgres:16","Command":"\"docker-entrypoint.sh\"","CreatedAt":"x","Status":"Exited (0) 1 hour ago","State":"exited","Ports":"","Mounts":"","Networks":"bridge"}
WARNING: something that is not json
`
	r := &fakeRunner{res: sshpool.ExecResult{Stdout: out}}
	list, err := New(r).ListContainers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "web" || list[0].State != "running" || list[1].State != "exited" {
		t.Fatalf("разбор: %+v", list)
	}
	if want := `docker 'ps' '-a' '--no-trunc' '--format' '{{json .}}'`; r.cmds[0] != want {
		t.Fatalf("команда:\n got %s\nwant %s", r.cmds[0], want)
	}
}

func TestContainerActionValidatesAndQuotes(t *testing.T) {
	r := &fakeRunner{}
	s := New(r)
	if err := s.ContainerAction(context.Background(), "stop", "web-1"); err != nil {
		t.Fatal(err)
	}
	if r.cmds[0] != "docker 'stop' 'web-1'" {
		t.Fatalf("команда: %s", r.cmds[0])
	}
	// Попытки внедрения команд не должны дойти до сервера.
	for _, bad := range []string{"x; rm -rf ~", "$(id)", "a b", "-f", ""} {
		r.cmds = nil
		err := s.ContainerAction(context.Background(), "stop", bad)
		if !errors.Is(err, validate.ErrInvalid) || len(r.cmds) != 0 {
			t.Errorf("ref %q: err=%v cmds=%v", bad, err, r.cmds)
		}
	}
	if err := s.ContainerAction(context.Background(), "exec", "web"); !errors.Is(err, validate.ErrInvalid) {
		t.Errorf("неизвестное действие должно отклоняться: %v", err)
	}
}

func TestCommandErrorClassification(t *testing.T) {
	cases := []struct {
		code   int
		stderr string
		want   ErrKind
	}{
		{127, "sh: 1: docker: not found", KindNotInstalled},
		{1, "permission denied while trying to connect to the Docker daemon socket", KindPermission},
		{1, "Error response from daemon: No such container: x", KindNotFound},
		{1, "Error response from daemon: conflict: unable to delete (must be forced)", KindConflict},
		{1, "boom", KindOther},
	}
	for _, c := range cases {
		r := &fakeRunner{res: sshpool.ExecResult{ExitCode: c.code, Stderr: c.stderr}}
		err := New(r).ContainerAction(context.Background(), "start", "x")
		ce, ok := AsCommandError(err)
		if !ok || ce.Kind != c.want {
			t.Errorf("stderr %q: kind=%v ok=%v, want %v", c.stderr, ce, ok, c.want)
		}
	}
}

func TestRunContainerBuildsSafeCommand(t *testing.T) {
	r := &fakeRunner{res: sshpool.ExecResult{Stdout: "deadbeef\n"}}
	id, err := New(r).RunContainer(context.Background(), RunOptions{
		Image: "nginx:1.27", Name: "web", Ports: []string{"8080:80"}, Env: []string{"MODE=prod"},
		Volumes: []string{"data:/usr/share/nginx/html:ro"}, Restart: "unless-stopped",
	})
	if err != nil || id != "deadbeef" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	want := `docker 'run' '-d' '--name' 'web' '--restart' 'unless-stopped' '-p' '8080:80' '-e' 'MODE=prod' '-v' 'data:/usr/share/nginx/html:ro' 'nginx:1.27'`
	if r.cmds[0] != want {
		t.Fatalf("команда:\n got %s\nwant %s", r.cmds[0], want)
	}
	r.cmds = nil
	_, err = New(r).RunContainer(context.Background(), RunOptions{Image: "nginx", Ports: []string{"80;id"}})
	if !errors.Is(err, validate.ErrInvalid) || len(r.cmds) != 0 {
		t.Fatalf("некорректный порт должен отклоняться до выполнения: %v", err)
	}
}

func TestLogsCommand(t *testing.T) {
	r := &fakeRunner{res: sshpool.ExecResult{Stdout: "log\n"}}
	out, err := New(r).Logs(context.Background(), "web", 99999)
	if err != nil || out != "log\n" {
		t.Fatal(out, err)
	}
	if !strings.Contains(r.cmds[0], "'--tail' '5000'") || !strings.HasSuffix(r.cmds[0], " 2>&1") {
		t.Fatalf("команда: %s", r.cmds[0])
	}
}

func TestParseVolumesAndUsage(t *testing.T) {
	vols, err := parseVolumes(`{"Driver":"local","Name":"data","Mountpoint":"/var/lib/docker/volumes/data/_data","Scope":"local"}
{"Driver":"local","Name":"cache","Mountpoint":"/x","Scope":"local"}`)
	if err != nil || len(vols) != 2 || vols[0].Name != "data" {
		t.Fatalf("%+v %v", vols, err)
	}
	usage := parseVolumeUsage("web|data,logs\ndb|data\nplain|\n")
	if len(usage["data"]) != 2 || usage["logs"][0] != "web" || len(usage["cache"]) != 0 {
		t.Fatalf("%v", usage)
	}
}

func TestParseImagesStatsInfo(t *testing.T) {
	imgs, err := parseImages(`{"ID":"sha256:aa","Repository":"nginx","Tag":"1.27","CreatedAt":"x","Size":"190MB"}`)
	if err != nil || len(imgs) != 1 || imgs[0].Repository != "nginx" {
		t.Fatalf("%+v %v", imgs, err)
	}
	st, err := parseStats(`{"CPUPerc":"0.5%","MemUsage":"10MiB / 1GiB","MemPerc":"1%","NetIO":"1kB / 2kB","BlockIO":"0B / 0B","PIDs":"3"}`)
	if err != nil || st.CPU != "0.5%" || st.PIDs != "3" {
		t.Fatalf("%+v %v", st, err)
	}
	ov, err := parseInfo(`{"ServerVersion":"27.0.1","Name":"srv","OperatingSystem":"Ubuntu 24.04","NCPU":4,"MemTotal":8000000000,"Containers":3,"ContainersRunning":2,"ContainersPaused":0,"ContainersStopped":1,"Images":5}`)
	if err != nil || ov.ServerVersion != "27.0.1" || ov.ContainersRunning != 2 || ov.Images != 5 {
		t.Fatalf("%+v %v", ov, err)
	}
	df := parseDF(`{"Type":"Images","TotalCount":"5","Active":"2","Size":"1GB","Reclaimable":"500MB (50%)"}`)
	if len(df) != 1 || df[0].Type != "Images" {
		t.Fatalf("%+v", df)
	}
}

func TestInspectFirstElement(t *testing.T) {
	r := &fakeRunner{res: sshpool.ExecResult{Stdout: `[{"Id":"abc","Name":"/web"}]`}}
	raw, err := New(r).InspectContainer(context.Background(), "web")
	if err != nil || !strings.Contains(string(raw), `"Id":"abc"`) {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestSearchImages(t *testing.T) {
	out := `{"Description":"Official build of Nginx.","IsAutomated":"","IsOfficial":"[OK]","Name":"nginx","StarCount":"21000"}
{"Description":"new format","IsAutomated":false,"IsOfficial":true,"Name":"redis","StarCount":12000}
`
	r := &fakeRunner{res: sshpool.ExecResult{Stdout: out}}
	list, err := New(r).SearchImages(context.Background(), "nginx", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "nginx" || !list[0].Official || list[0].Stars != 21000 || !list[1].Official || list[1].Stars != 12000 {
		t.Fatalf("разбор: %+v", list)
	}
	if want := `docker 'search' '--limit' '10' '--format' '{{json .}}' 'nginx'`; r.cmds[0] != want {
		t.Fatalf("команда:\n got %s\nwant %s", r.cmds[0], want)
	}
	r.cmds = nil
	for _, bad := range []string{"", "a;b", "$(id)", "a b", "-x", "`id`"} {
		if _, err := New(r).SearchImages(context.Background(), bad, 10); !errors.Is(err, validate.ErrInvalid) {
			t.Fatalf("%q: ожидали ErrInvalid, получили %v", bad, err)
		}
	}
	if len(r.cmds) != 0 {
		t.Fatalf("плохие запросы не должны доходить до сервера: %v", r.cmds)
	}
}
