package mongostore

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/psg1g/dockerweb/backend/internal/journal"
)

// Проверяем перевод фильтров журнала в запрос MongoDB (без подключения к БД).
func TestFilterBuildsQuery(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	q := filter("u@h:22", journal.Filter{Action: "stop", Status: "error", From: from, Query: "a.b(c"})
	if q["server"] != "u@h:22" || q["action"] != "stop" || q["success"] != false {
		t.Fatalf("простые условия: %v", q)
	}
	tr, ok := q["time"].(bson.M)
	if !ok || !tr["$gte"].(time.Time).Equal(from) {
		t.Fatalf("диапазон дат: %v", q["time"])
	}
	if _, has := tr["$lte"]; has {
		t.Fatal("верхней границы быть не должно")
	}
	or, ok := q["$or"].(bson.A)
	if !ok || len(or) != 3 {
		t.Fatalf("поиск по тексту: %v", q["$or"])
	}
	rx := or[0].(bson.M)["action"].(bson.M)
	if rx["$regex"] != `a\.b\(c` || rx["$options"] != "i" {
		t.Fatalf("спецсимволы поиска должны быть экранированы: %v", rx)
	}
}

func TestFilterOmitsEmpty(t *testing.T) {
	q := filter("s", journal.Filter{Status: "ok"})
	if len(q) != 2 || q["success"] != true {
		t.Fatalf("лишние условия: %v", q)
	}
}
