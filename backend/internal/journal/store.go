package journal

import (
	"context"
	"sync"
)

// Store — хранилище журнала действий. Записи привязаны к «серверу» — строке вида
// user@host:port, поэтому история сохраняется между сеансами и перезапусками
// (если хранилище постоянное — MongoDB) и не смешивается между разными серверами.
type Store interface {
	// Add сохраняет запись.
	Add(ctx context.Context, server string, e Entry) error
	// Query возвращает страницу записей с учётом фильтра (поиск, действие, результат, даты).
	Query(ctx context.Context, server string, f Filter) (Page, error)
	// Close освобождает ресурсы (соединение с БД).
	Close(ctx context.Context) error
}

// MemoryStore — хранилище в памяти процесса (запасной вариант, если MongoDB не настроена).
// История теряется при перезапуске бэкенда.
type MemoryStore struct {
	mu      sync.Mutex
	perHost int
	byHost  map[string]*Journal
}

// NewMemoryStore создаёт хранилище, держащее до perHost последних записей на каждый сервер.
func NewMemoryStore(perHost int) *MemoryStore {
	return &MemoryStore{perHost: perHost, byHost: map[string]*Journal{}}
}

// journal возвращает кольцевой буфер записей конкретного сервера, создавая его при первом обращении (под защитой мьютекса).
func (m *MemoryStore) journal(server string) *Journal {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.byHost[server]
	if j == nil {
		j = New(m.perHost)
		m.byHost[server] = j
	}
	return j
}

// Add реализует Store.
func (m *MemoryStore) Add(_ context.Context, server string, e Entry) error {
	m.journal(server).Add(e)
	return nil
}

// Query реализует Store.
func (m *MemoryStore) Query(_ context.Context, server string, f Filter) (Page, error) {
	return m.journal(server).Query(f), nil
}

// Close реализует Store (освобождать нечего).
func (m *MemoryStore) Close(context.Context) error { return nil }
