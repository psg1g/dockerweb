package validate

import (
	"errors"
	"testing"
)

func TestContainerRef(t *testing.T) {
	good := []string{"web", "my-app_1", "3f2a9c1b7d0e", "a.b"}
	bad := []string{"", "-rm", "a b", "x;id", "$(id)", "a/b", "`id`", "a\nb"}
	for _, s := range good {
		if err := ContainerRef(s); err != nil {
			t.Errorf("ContainerRef(%q) неожиданно отклонён: %v", s, err)
		}
	}
	for _, s := range bad {
		if err := ContainerRef(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("ContainerRef(%q) должен быть отклонён", s)
		}
	}
}

func TestImageRef(t *testing.T) {
	for _, s := range []string{"nginx", "nginx:1.27", "ghcr.io/org/app:v1", "repo@sha256:abc"} {
		if err := ImageRef(s); err != nil {
			t.Errorf("ImageRef(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "-f", "a b", "a;b", "../x", "a$b"} {
		if err := ImageRef(s); err == nil {
			t.Errorf("ImageRef(%q) должен быть отклонён", s)
		}
	}
}

func TestPortMapping(t *testing.T) {
	for _, s := range []string{"8080:80", "443:443/tcp", "53:53/udp"} {
		if err := PortMapping(s); err != nil {
			t.Errorf("PortMapping(%q): %v", s, err)
		}
	}
	for _, s := range []string{"80", "0:80", "70000:80", "a:b", "80:80/icmp", "80:80;id"} {
		if err := PortMapping(s); err == nil {
			t.Errorf("PortMapping(%q) должен быть отклонён", s)
		}
	}
}

func TestVolumeMount(t *testing.T) {
	for _, s := range []string{"data:/var/lib/data", "/srv/x:/data:ro", "vol:/d:rw"} {
		if err := VolumeMount(s); err != nil {
			t.Errorf("VolumeMount(%q): %v", s, err)
		}
	}
	for _, s := range []string{"data", "data:data", "/a:/b:xx", "a:/b;id", "/a/../etc:/b", "a b:/c"} {
		if err := VolumeMount(s); err == nil {
			t.Errorf("VolumeMount(%q) должен быть отклонён", s)
		}
	}
}

func TestEnvVar(t *testing.T) {
	if err := EnvVar("MODE=prod"); err != nil {
		t.Error(err)
	}
	for _, s := range []string{"MODE", "1A=b", "A B=c", "A=b\nc"} {
		if err := EnvVar(s); err == nil {
			t.Errorf("EnvVar(%q) должен быть отклонён", s)
		}
	}
}

func TestHostAndUser(t *testing.T) {
	for _, s := range []string{"example.com", "192.168.0.10", "::1", "srv-1"} {
		if err := HostName(s); err != nil {
			t.Errorf("HostName(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "a b", "host;id", "-bad", "a/b"} {
		if err := HostName(s); err == nil {
			t.Errorf("HostName(%q) должен быть отклонён", s)
		}
	}
	if err := Username("root"); err != nil {
		t.Error(err)
	}
	if err := Username("a b"); err == nil {
		t.Error("пробел в имени пользователя недопустим")
	}
}

func TestPort(t *testing.T) {
	if Port(22, 1) != nil || Port(0, 0) != nil {
		t.Error("корректные порты отклонены")
	}
	if Port(0, 1) == nil || Port(70000, 1) == nil || Port(80, 1024) == nil {
		t.Error("некорректные порты приняты")
	}
}
