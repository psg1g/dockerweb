// Пакет journal — небольшой журнал действий пользователя в памяти.
// Хранит последние N записей на сеанс (кольцевой буфер), БД не требуется.
package journal

import (
	"sort"
	"strings"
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

// Filter — условия выборки из журнала. Пустые поля не учитываются.
type Filter struct {
	Query   string    // подстрока в действии, объекте или сообщении (без учёта регистра)
	Action  string    // точное название действия (start, stop, pull…)
	Status  string    // "ok" — только успешные, "error" — только ошибки
	From    time.Time // не раньше (включительно)
	To      time.Time // не позже (включительно)
	Page    int       // номер страницы, с 1
	PerPage int       // записей на странице
}

// Page — результат выборки: одна страница записей и общие сведения.
type Page struct {
	Items   []Entry  `json:"items"`
	Total   int      `json:"total"`   // сколько записей подошло под фильтр
	Page    int      `json:"page"`    // текущая страница
	PerPage int      `json:"perPage"` // размер страницы
	Pages   int      `json:"pages"`   // всего страниц (минимум 1)
	Actions []string `json:"actions"` // все встречающиеся действия — для выпадающего списка
}

// Query применяет фильтр и возвращает запрошенную страницу (новые записи первыми).
func (j *Journal) Query(f Filter) Page {
	if f.PerPage < 1 {
		f.PerPage = 20
	}
	if f.PerPage > 100 {
		f.PerPage = 100
	}
	if f.Page < 1 {
		f.Page = 1
	}
	all := j.List()
	seen := map[string]bool{}
	var actions []string
	matched := []Entry{}
	q := strings.ToLower(strings.TrimSpace(f.Query))
	for _, e := range all {
		if !seen[e.Action] {
			seen[e.Action] = true
			actions = append(actions, e.Action)
		}
		if f.Action != "" && e.Action != f.Action {
			continue
		}
		if f.Status == "ok" && !e.Success || f.Status == "error" && e.Success {
			continue
		}
		if !f.From.IsZero() && e.Time.Before(f.From) || !f.To.IsZero() && e.Time.After(f.To) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Action+" "+e.Object+" "+e.Message), q) {
			continue
		}
		matched = append(matched, e)
	}
	sort.Strings(actions)
	pages := (len(matched) + f.PerPage - 1) / f.PerPage
	if pages < 1 {
		pages = 1
	}
	if f.Page > pages { // запросили страницу за пределами — отдаём последнюю
		f.Page = pages
	}
	from := (f.Page - 1) * f.PerPage
	to := from + f.PerPage
	if to > len(matched) {
		to = len(matched)
	}
	if actions == nil {
		actions = []string{}
	}
	return Page{Items: matched[from:to], Total: len(matched), Page: f.Page, PerPage: f.PerPage, Pages: pages, Actions: actions}
}
