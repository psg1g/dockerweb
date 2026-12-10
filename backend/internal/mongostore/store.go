// Пакет mongostore — постоянное хранилище журнала действий в MongoDB.
// Реализует journal.Store; подключается, если задана переменная MONGO_URI.
package mongostore

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/psg1g/dockerweb/backend/internal/journal"
)

// doc — документ коллекции journal. Поле server = «user@host:port».
type doc struct {
	Server  string    `bson:"server"`
	Time    time.Time `bson:"time"`
	Action  string    `bson:"action"`
	Object  string    `bson:"object"`
	Success bool      `bson:"success"`
	Message string    `bson:"message,omitempty"`
}

// Store хранит журнал в коллекции MongoDB.
type Store struct {
	client *mongo.Client
	coll   *mongo.Collection
}

var _ journal.Store = (*Store)(nil)

// Open подключается к MongoDB, проверяет связь и создаёт индексы.
// ttlDays > 0 — записи старше этого срока удаляются самой MongoDB (TTL-индекс).
func Open(ctx context.Context, uri, dbName string, ttlDays int) (*Store, error) {
	opts := options.Client().ApplyURI(uri).SetServerSelectionTimeout(5 * time.Second)
	client, err := mongo.Connect(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("mongodb: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if err := client.Ping(pctx, nil); err != nil {
		_ = client.Disconnect(ctx)
		return nil, fmt.Errorf("mongodb: нет связи (%w)", err)
	}
	coll := client.Database(dbName).Collection("journal")
	models := []mongo.IndexModel{
		// Основной запрос: записи сервера, новые первыми.
		{Keys: bson.D{{Key: "server", Value: 1}, {Key: "time", Value: -1}}},
	}
	if ttlDays > 0 {
		models = append(models, mongo.IndexModel{
			Keys:    bson.D{{Key: "time", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(int32(ttlDays * 24 * 3600)),
		})
	}
	if _, err := coll.Indexes().CreateMany(pctx, models); err != nil {
		_ = client.Disconnect(ctx)
		return nil, fmt.Errorf("mongodb: индексы: %w", err)
	}
	return &Store{client: client, coll: coll}, nil
}

// Add сохраняет запись.
func (s *Store) Add(ctx context.Context, server string, e journal.Entry) error {
	_, err := s.coll.InsertOne(ctx, doc{Server: server, Time: e.Time, Action: e.Action, Object: e.Object, Success: e.Success, Message: e.Message})
	return err
}

// filter переводит условия журнала в запрос MongoDB.
func filter(server string, f journal.Filter) bson.M {
	q := bson.M{"server": server}
	if f.Action != "" {
		q["action"] = f.Action
	}
	switch f.Status {
	case "ok":
		q["success"] = true
	case "error":
		q["success"] = false
	}
	tr := bson.M{}
	if !f.From.IsZero() {
		tr["$gte"] = f.From
	}
	if !f.To.IsZero() {
		tr["$lte"] = f.To
	}
	if len(tr) > 0 {
		q["time"] = tr
	}
	if f.Query != "" {
		// Поиск подстроки без учёта регистра; QuoteMeta экранирует спецсимволы regex,
		// чтобы пользовательский ввод не превращался в выражение.
		rx := bson.M{"$regex": regexp.QuoteMeta(f.Query), "$options": "i"}
		q["$or"] = bson.A{bson.M{"action": rx}, bson.M{"object": rx}, bson.M{"message": rx}}
	}
	return q
}

// Query возвращает страницу записей: фильтрация, сортировка и деление на страницы — на стороне MongoDB.
func (s *Store) Query(ctx context.Context, server string, f journal.Filter) (journal.Page, error) {
	f = f.Normalized()
	q := filter(server, f)
	total, err := s.coll.CountDocuments(ctx, q)
	if err != nil {
		return journal.Page{}, err
	}
	f = f.Clamp(int(total))
	find := options.Find().
		SetSort(bson.D{{Key: "time", Value: -1}}).
		SetSkip(int64((f.Page - 1) * f.PerPage)).
		SetLimit(int64(f.PerPage))
	cur, err := s.coll.Find(ctx, q, find)
	if err != nil {
		return journal.Page{}, err
	}
	var docs []doc
	if err := cur.All(ctx, &docs); err != nil {
		return journal.Page{}, err
	}
	items := make([]journal.Entry, 0, len(docs))
	for _, d := range docs {
		items = append(items, journal.Entry{Time: d.Time.UTC(), Action: d.Action, Object: d.Object, Success: d.Success, Message: d.Message})
	}
	// Список действий для выпадающего фильтра — по всей истории этого сервера.
	actions := []string{}
	vals, err := s.coll.Distinct(ctx, "action", bson.M{"server": server})
	if err != nil {
		return journal.Page{}, err
	}
	for _, v := range vals {
		if a, ok := v.(string); ok {
			actions = append(actions, a)
		}
	}
	sort.Strings(actions)
	return journal.Page{Items: items, Total: int(total), Page: f.Page, PerPage: f.PerPage, Pages: journal.PagesFor(int(total), f.PerPage), Actions: actions}, nil
}

// Close закрывает соединение с MongoDB.
func (s *Store) Close(ctx context.Context) error { return s.client.Disconnect(ctx) }
