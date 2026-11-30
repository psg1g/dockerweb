package hostkeys

import (
	"path/filepath"
	"testing"
)

func TestStorePersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "known.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("h:22"); ok {
		t.Fatal("в пустом хранилище не должно быть записей")
	}
	if err := s.Add("h:22", Entry{KeyType: "ssh-ed25519", Fingerprint: "SHA256:abc"}); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	e, ok := s2.Get("h:22")
	if !ok || e.Fingerprint != "SHA256:abc" || e.AddedAt.IsZero() {
		t.Fatalf("запись не восстановилась: %+v ok=%v", e, ok)
	}
}
