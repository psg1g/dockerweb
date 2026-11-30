// Пакет journal — небольшой журнал действий пользователя в памяти.
// Хранит последние N записей на сеанс (кольцевой буфер), БД не требуется.
package journal

import (
	"sync"
	"time"
)

// Entry — одна запись журнала.
type Entry struct {
	Time    time.Time `json:"time"`
	Action  string    `json:"action"`
	Object  string    `json:"object"`
	Success bool      `json:"success"`
	Message string    `json:"message,omitempty"`
}

// Journal — потокобезопасный журнал фиксированной ёмкости.
type Journal struct {
	mu    sync.Mutex
	max   int
	items []Entry
}

// New создаёт журнал на max записей.
func New(max int) *Journal { return &Journal{max: max} }

// Add добавляет запись; при переполнении удаляется самая старая.
func (j *Journal) Add(e Entry) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	j.items = append(j.items, e)
	if len(j.items) > j.max {
		j.items = j.items[len(j.items)-j.max:]
	}
}

// List возвращает записи, самые новые первыми.
func (j *Journal) List() []Entry {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]Entry, len(j.items))
	for i, e := range j.items {
		out[len(j.items)-1-i] = e
	}
	return out
}
