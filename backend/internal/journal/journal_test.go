package journal

import (
	"context"
	"testing"
	"time"
)

func TestRingBuffer(t *testing.T) {
	j := New(3)
	for _, a := range []string{"a", "b", "c", "d"} {
		j.Add(Entry{Action: a})
	}
	got := j.List()
	if len(got) != 3 || got[0].Action != "d" || got[2].Action != "b" {
		t.Fatalf("неожиданный порядок: %+v", got)
	}
}

func TestQueryFilterAndPaging(t *testing.T) {
	j := New(100)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 25; i++ {
		e := Entry{Time: base.Add(time.Duration(i) * time.Hour), Action: "start", Object: "web", Success: true}
		if i%5 == 0 {
			e = Entry{Time: e.Time, Action: "remove", Object: "db", Success: false, Message: "No such container"}
		}
		j.Add(e)
	}
	p := j.Query(Filter{PerPage: 10})
	if p.Total != 25 || p.Pages != 3 || len(p.Items) != 10 || p.Items[0].Time.Before(p.Items[9].Time) {
		t.Fatalf("страницы или порядок: %+v", p)
	}
	if p = j.Query(Filter{PerPage: 10, Page: 3}); len(p.Items) != 5 {
		t.Fatalf("последняя страница: %d", len(p.Items))
	}
	if p = j.Query(Filter{PerPage: 10, Page: 99}); p.Page != 3 {
		t.Fatalf("страница за пределами должна сводиться к последней: %d", p.Page)
	}
	if p = j.Query(Filter{Status: "error"}); p.Total != 5 {
		t.Fatalf("ошибки: %d", p.Total)
	}
	if p = j.Query(Filter{Query: "SUCH"}); p.Total != 5 {
		t.Fatalf("поиск по сообщению: %d", p.Total)
	}
	if p = j.Query(Filter{Action: "start", Status: "ok"}); p.Total != 20 {
		t.Fatalf("действие+статус: %d", p.Total)
	}
	if p = j.Query(Filter{From: base.Add(10 * time.Hour), To: base.Add(14 * time.Hour)}); p.Total != 5 {
		t.Fatalf("диапазон: %d", p.Total)
	}
	if p = j.Query(Filter{Query: "нет такого"}); p.Total != 0 || p.Pages != 1 || len(p.Items) != 0 || p.Actions == nil {
		t.Fatalf("пустая выборка: %+v", p)
	}
	if p = j.Query(Filter{PerPage: 1000}); p.PerPage != 100 {
		t.Fatalf("максимум на странице: %d", p.PerPage)
	}
}

func TestMemoryStoreSeparatesServers(t *testing.T) {
	st := NewMemoryStore(50)
	ctx := context.Background()
	_ = st.Add(ctx, "a@h1:22", Entry{Action: "start", Object: "web", Success: true})
	_ = st.Add(ctx, "a@h1:22", Entry{Action: "stop", Object: "web", Success: false, Message: "boom"})
	_ = st.Add(ctx, "b@h2:22", Entry{Action: "pull", Object: "nginx", Success: true})
	p, err := st.Query(ctx, "a@h1:22", Filter{})
	if err != nil || p.Total != 2 {
		t.Fatalf("сервер h1: %+v %v", p, err)
	}
	if p, _ = st.Query(ctx, "b@h2:22", Filter{Query: "NGINX"}); p.Total != 1 {
		t.Fatalf("сервер h2: %+v", p)
	}
	if p, _ = st.Query(ctx, "nobody@x:22", Filter{}); p.Total != 0 || p.Pages != 1 {
		t.Fatalf("неизвестный сервер: %+v", p)
	}
}
