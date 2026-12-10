// Файл middleware.go — «промежуточные слои» HTTP: код, который выполняется
// до/после обработчика любого запроса.
//   - cors          — разрешает запросы с фронтенда (другой адрес/порт) и отвечает на preflight (OPTIONS);
//   - originGuard   — не пускает изменяющие запросы (POST/DELETE) с чужих сайтов (защита от CSRF);
//   - secureHeaders — добавляет защитные заголовки;
//   - logging       — пишет в лог метод, путь и время (без тел запросов, чтобы не светить пароли);
//   - recoverer     — превращает панику в ответ 500, чтобы сервер не упал;
//   - rateLimiter   — ограничивает частоту попыток входа (защита от подбора пароля).
package api

import (
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"time"
)

// cors разрешает браузеру на странице с одного адреса (например, Vite на
// http://localhost:5173) обращаться к API на другом адресе (:8080).
//
// Как это работает:
//  1. Браузер добавляет к кросс-доменному запросу заголовок Origin.
//  2. Для «непростых» запросов (JSON, DELETE) он сначала шлёт предзапрос
//     OPTIONS (preflight) и спрашивает, можно ли.
//  3. Если Origin есть в нашем белом списке, отвечаем заголовками
//     Access-Control-Allow-*; иначе браузер сам заблокирует ответ.
//
// Access-Control-Allow-Credentials: true нужен, чтобы браузер отправлял cookie
// сеанса. С credentials запрещено значение "*", поэтому подставляем конкретный
// Origin из белого списка и добавляем Vary: Origin для корректного кеширования.
func cors(allowed []string, next http.Handler) http.Handler {
	set := make(map[string]bool, len(allowed))
	for _, o := range allowed {
		set[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		h := w.Header()
		h.Add("Vary", "Origin")
		ok := origin != "" && set[origin]
		if ok {
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
		}
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			h.Add("Vary", "Access-Control-Request-Method")
			h.Add("Vary", "Access-Control-Request-Headers")
			if ok {
				h.Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Content-Type")
				h.Set("Access-Control-Max-Age", "600")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// originGuard — защита от CSRF: запросы, меняющие состояние, с чужого Origin
// отклоняются. Запрос без Origin идёт не из браузера (curl, тесты) и подделать
// его с чужой страницы нельзя, поэтому он допускается.
func originGuard(allowed []string, deployLimit int64, next http.Handler) http.Handler {
	set := make(map[string]bool, len(allowed))
	for _, o := range allowed {
		set[o] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if o := r.Header.Get("Origin"); o != "" && !set[o] {
				writeError(w, http.StatusForbidden, "bad_origin", "Запрос с неразрешённого источника.", nil)
				return
			}
			limit := int64(1 << 20) // обычные запросы — не более 1 МБ
			if r.URL.Path == "/api/deploy" {
				limit = deployLimit // загрузка проекта — свой, больший предел
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// secureHeaders добавляет защитные заголовки и запрещает кеширование ответов API.
func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

// WriteHeader — запоминает код ответа для лога.
func (w *statusWriter) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }

// Flush нужен потоковым ответам (SSE): иначе обёртка скрыла бы http.Flusher.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// logging пишет по строке на запрос. Тела запросов НЕ логируются (там пароли).
func logging(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		log.Info("http", "method", r.Method, "path", r.URL.Path, "status", sw.status, "ms", time.Since(start).Milliseconds())
	})
}

// recoverer не даёт панике в обработчике уронить весь сервер.
func recoverer(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				log.Error("panic", "value", v, "stack", string(debug.Stack()))
				writeError(w, http.StatusInternalServerError, "internal", "Внутренняя ошибка сервера.", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// rateLimiter ограничивает число попыток входа с одного IP за окно времени
// (защита от перебора паролей).
type rateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	limit  int
	window time.Duration
	now    func() time.Time
}

// newRateLimiter — создаёт ограничитель: не больше limit попыток за окно window с одного IP.
func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{hits: map[string][]time.Time{}, limit: limit, window: window, now: time.Now}
}

// allow — true, если очередная попытка укладывается в лимит.
func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	if len(l.hits) > 1000 { // не даём карте расти бесконечно
		for k, ts := range l.hits {
			if len(ts) == 0 || !ts[len(ts)-1].After(cutoff) {
				delete(l.hits, k)
			}
		}
	}
	return true
}

// clientIP берёт адрес из соединения. Заголовкам X-Forwarded-For не доверяем:
// их легко подделать, а значит, ими можно обойти ограничение.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
