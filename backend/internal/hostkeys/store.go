// Пакет hostkeys хранит доверенные отпечатки ключей SSH-серверов.
//
// Идея та же, что у ~/.ssh/known_hosts: при первом подключении пользователь
// видит отпечаток и подтверждает его (TOFU — trust on first use). Если позже
// отпечаток изменился, подключение блокируется: это может быть подмена
// сервера (атака «человек посередине»).
package hostkeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Entry — запись об одном сервере.
type Entry struct {
	KeyType     string    `json:"keyType"`
	Fingerprint string    `json:"fingerprint"`
	AddedAt     time.Time `json:"addedAt"`
}

// Store — потокобезопасное хранилище, сохраняемое в JSON-файле.
type Store struct {
	path string
	mu   sync.Mutex
	keys map[string]Entry
}

// Open загружает хранилище из файла (если он есть) и готовит каталог.
func Open(path string) (*Store, error) {
	s := &Store{path: path, keys: map[string]Entry{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("hostkeys: каталог: %w", err)
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("hostkeys: чтение: %w", err)
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &s.keys); err != nil {
			return nil, fmt.Errorf("hostkeys: разбор %s: %w", path, err)
		}
	}
	return s, nil
}

// Get возвращает запись для "host:port".
func (s *Store) Get(hostPort string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.keys[hostPort]
	return e, ok
}

// Add сохраняет запись и атомарно перезаписывает файл (через временный файл).
func (s *Store) Add(hostPort string, e Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.AddedAt.IsZero() {
		e.AddedAt = time.Now().UTC()
	}
	s.keys[hostPort] = e
	data, err := json.MarshalIndent(s.keys, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("hostkeys: запись: %w", err)
	}
	return os.Rename(tmp, s.path)
}
