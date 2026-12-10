// Файл server.go — главный файл HTTP API: здесь таблица маршрутов (какой URL
// какая функция обрабатывает) и сами обработчики.
//
// Как устроен запрос:
//  1. Браузер вызывает POST /api/connect — сервер открывает SSH-соединение,
//     кладёт его в пул и выдаёт cookie dm_session (идентификатор сеанса).
//  2. Следующие запросы (контейнеры, образы…) приходят с этой cookie; обёртка
//     s.session находит по ней соединение в пуле и передаёт обработчику.
//  3. Обработчик через пакет docker выполняет команду на удалённом сервере
//     и возвращает результат в JSON.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/psg1g/dockerweb/backend/internal/config"
	"github.com/psg1g/dockerweb/backend/internal/docker"
	"github.com/psg1g/dockerweb/backend/internal/journal"
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
	"github.com/psg1g/dockerweb/backend/internal/validate"
)

const cookieName = "dm_session"

// Server — HTTP-обработчики приложения.
type Server struct {
	cfg     config.Config
	pool    *sshpool.Pool
	log     *slog.Logger
	limiter *rateLimiter

	journal journal.Store // журнал действий (MongoDB или память)

	deploying sync.Map // «сервер|имя» → struct{}: какие развёртывания идут прямо сейчас
}

// New создаёт сервер. По умолчанию журнал хранится в памяти; постоянное хранилище задаёт SetJournal.
func New(cfg config.Config, pool *sshpool.Pool, log *slog.Logger) *Server {
	s := &Server{
		cfg: cfg, pool: pool, log: log,
		limiter: newRateLimiter(cfg.LoginRatePerMin, time.Minute),
		journal: journal.NewMemoryStore(1000),
	}
	return s
}

// SetJournal подменяет хранилище журнала (например, на MongoDB). Вызывать до Handler().
func (s *Server) SetJournal(st journal.Store) { s.journal = st }

// Handler собирает маршруты и цепочку middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "connections": s.pool.Len()})
	})

	// Подключение и сеанс.
	mux.HandleFunc("POST /api/connect", s.handleConnect)
	mux.HandleFunc("POST /api/disconnect", s.handleDisconnect)
	mux.HandleFunc("GET /api/session", s.handleSession)

	// Всё остальное требует действующего сеанса.
	mux.HandleFunc("GET /api/overview", s.session(s.handleOverview))
	mux.HandleFunc("GET /api/journal", s.session(s.handleJournal))

	mux.HandleFunc("GET /api/containers", s.session(s.handleContainers))
	mux.HandleFunc("POST /api/containers", s.session(s.handleRunContainer))
	mux.HandleFunc("GET /api/containers/{id}", s.session(s.handleInspectContainer))
	mux.HandleFunc("DELETE /api/containers/{id}", s.session(s.handleRemoveContainer))
	mux.HandleFunc("POST /api/containers/{id}/{action}", s.session(s.handleContainerAction))
	mux.HandleFunc("GET /api/containers/{id}/logs", s.session(s.handleLogs))
	mux.HandleFunc("GET /api/containers/{id}/logs/stream", s.session(s.handleLogStream))
	mux.HandleFunc("GET /api/containers/{id}/stats", s.session(s.handleStats))

	mux.HandleFunc("GET /api/images", s.session(s.handleImages))
	mux.HandleFunc("GET /api/images/search", s.session(s.handleSearchImages))
	mux.HandleFunc("POST /api/images/pull", s.session(s.handlePullImage))
	mux.HandleFunc("POST /api/images/prune", s.session(s.handlePruneImages))
	mux.HandleFunc("DELETE /api/images", s.session(s.handleRemoveImage))

	mux.HandleFunc("POST /api/deploy", s.session(s.handleDeploy))

	mux.HandleFunc("GET /api/volumes", s.session(s.handleVolumes))
	mux.HandleFunc("POST /api/volumes", s.session(s.handleCreateVolume))
	mux.HandleFunc("POST /api/volumes/prune", s.session(s.handlePruneVolumes))
	mux.HandleFunc("DELETE /api/volumes/{name}", s.session(s.handleRemoveVolume))

	mux.HandleFunc("GET /api/tunnels", s.session(s.handleTunnels))
	mux.HandleFunc("POST /api/tunnels", s.session(s.handleOpenTunnel))
	mux.HandleFunc("DELETE /api/tunnels/{id}", s.session(s.handleCloseTunnel))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "Такого метода API нет.", nil)
	})

	// Порядок: снаружи внутрь. CORS стоит раньше всего, чтобы preflight-запросы
	// OPTIONS отвечались без проверки сеанса.
	var h http.Handler = mux
	h = originGuard(s.cfg.AllowedOrigins, s.deployMaxBytes()+(1<<20), h)
	h = secureHeaders(h)
	h = cors(s.cfg.AllowedOrigins, h)
	h = logging(s.log, h)
	h = recoverer(s.log, h)
	return h
}

// ---------- сеанс ----------

type sessionHandler func(w http.ResponseWriter, r *http.Request, c *sshpool.Conn)

// session проверяет cookie и находит соединение пользователя в пуле.
func (s *Server) session(h sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.connFromRequest(r)
		if !ok {
			s.clearCookie(w)
			writeError(w, http.StatusUnauthorized, "no_session", "Нет активного подключения. Подключитесь к серверу.", nil)
			return
		}
		h(w, r, c)
	}
}

// connFromRequest — достаёт из cookie идентификатор сеанса и находит SSH-соединение в пуле.
func (s *Server) connFromRequest(r *http.Request) (*sshpool.Conn, bool) {
	ck, err := r.Cookie(cookieName)
	if err != nil || ck.Value == "" {
		return nil, false
	}
	return s.pool.Get(ck.Value)
}

// setCookie — выдаёт браузеру cookie сеанса (HttpOnly — JavaScript её прочитать не может).
func (s *Server) setCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/",
		HttpOnly: true, // JavaScript страницы не может прочитать идентификатор сеанса
		Secure:   s.cfg.CookieSecure, SameSite: s.cfg.CookieSameSite,
	})
}

// clearCookie — удаляет cookie сеанса при выходе.
func (s *Server) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: s.cfg.CookieSameSite,
	})
}

type sessionInfo struct {
	Connected    bool      `json:"connected"`
	Host         string    `json:"host,omitempty"`
	Port         int       `json:"port,omitempty"`
	Username     string    `json:"username,omitempty"`
	State        string    `json:"state,omitempty"`
	LastError    string    `json:"lastError,omitempty"`
	ConnectedAt  time.Time `json:"connectedAt,omitempty"`
	LastActivity time.Time `json:"lastActivity,omitempty"`
}

// infoOf — собирает безопасную для показа информацию о соединении (без паролей).
func infoOf(c *sshpool.Conn) sessionInfo {
	st := c.Status()
	return sessionInfo{
		Connected: true, Host: c.Host, Port: c.Port, Username: c.Username,
		State: string(st.State), LastError: st.LastError, ConnectedAt: c.ConnectedAt, LastActivity: st.LastActivity,
	}
}

// decode — читает JSON из тела запроса; лишние поля и слишком большие тела отклоняются.
func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: тело запроса не является корректным JSON", validate.ErrInvalid)
	}
	return nil
}

// contextWithTimeout — контекст запроса с ограничением по времени.
func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}

// cmdCtx — создаёт контекст с таймаутом COMMAND_TIMEOUT, чтобы команда не висела вечно.
func (s *Server) cmdCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), s.cfg.CommandTimeout)
}

// serverKey — ключ журнала: записи принадлежат серверу (user@host:port), а не сеансу,
// поэтому история остаётся доступной после повторного входа.
func serverKey(c *sshpool.Conn) string { return fmt.Sprintf("%s@%s:%d", c.Username, c.Host, c.Port) }

// record добавляет запись в журнал действий. Сбой хранилища не должен ломать само
// действие, поэтому ошибка только пишется в лог.
func (s *Server) record(c *sshpool.Conn, action, object string, err error) {
	e := journal.Entry{Time: time.Now().UTC(), Action: action, Object: object, Success: err == nil}
	if err != nil {
		e.Message = err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if serr := s.journal.Add(ctx, serverKey(c), e); serr != nil {
		s.log.Error("journal add", "err", serr)
	}
}

// ---------- подключение ----------

type connectRequest struct {
	Host             string `json:"host"`
	Port             int    `json:"port"`
	Username         string `json:"username"`
	AuthType         string `json:"authType"`
	Password         string `json:"password"`
	PrivateKey       string `json:"privateKey"`
	Passphrase       string `json:"passphrase"`
	TrustFingerprint string `json:"trustFingerprint"`
}

// handleConnect — POST /api/connect: проверяет ввод, открывает SSH-соединение в пуле и выдаёт cookie сеанса.
func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if !s.limiter.allow(clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", "Слишком много попыток входа. Подождите минуту.", nil)
		return
	}
	var req connectRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	req.Host, req.Username = strings.TrimSpace(req.Host), strings.TrimSpace(req.Username)
	if req.Port == 0 {
		req.Port = 22
	}
	if err := firstErr(
		validate.HostName(req.Host), validate.Port(req.Port, 1), validate.Username(req.Username),
		checkAuth(req),
	); err != nil {
		s.fail(w, err)
		return
	}

	// Повторный вход закрывает предыдущее соединение этого браузера.
	if old, ok := s.connFromRequest(r); ok {
		s.pool.Close(old.ID)
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.DialTimeout+5*time.Second)
	defer cancel()
	c, err := s.pool.Open(ctx, sshpool.ConnectParams{
		Host: req.Host, Port: req.Port, Username: req.Username, AuthType: req.AuthType,
		Password: req.Password, PrivateKey: req.PrivateKey, Passphrase: req.Passphrase,
		TrustFingerprint: req.TrustFingerprint,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.setCookie(w, c.ID)
	s.record(c, "connect", fmt.Sprintf("%s@%s:%d", req.Username, req.Host, req.Port), nil)

	// Подключение к SSH удалось; отдельно проверяем, доступен ли Docker.
	dctx, dcancel := s.cmdCtx(r)
	defer dcancel()
	dk := map[string]any{"ok": true}
	ver, derr := docker.New(c).ServerVersion(dctx)
	if derr != nil {
		dk["ok"] = false
		dk["error"] = derr.Error()
		if ce, ok := docker.AsCommandError(derr); ok {
			dk["code"] = map[docker.ErrKind]string{
				docker.KindNotInstalled: "docker_not_installed", docker.KindPermission: "docker_permission",
			}[ce.Kind]
		}
	} else {
		dk["version"] = ver
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": infoOf(c), "docker": dk})
}

// checkAuth — проверяет, что для выбранного способа входа (пароль/ключ) переданы нужные поля.
func checkAuth(req connectRequest) error {
	switch req.AuthType {
	case "password":
		if req.Password == "" {
			return fmt.Errorf("%w: введите пароль", validate.ErrInvalid)
		}
	case "key":
		if req.PrivateKey == "" || len(req.PrivateKey) > 64<<10 {
			return fmt.Errorf("%w: вставьте приватный ключ (до 64 КБ)", validate.ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: authType должен быть password или key", validate.ErrInvalid)
	}
	return nil
}

// firstErr — возвращает первую непустую ошибку из списка.
func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// handleDisconnect — POST /api/disconnect: закрывает SSH-соединение и туннели, удаляет cookie.
func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if c, ok := s.connFromRequest(r); ok {
		s.pool.Close(c.ID)
	}
	s.clearCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"connected": false})
}

// handleSession — GET /api/session: подключён ли пользователь и к какому серверу.
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connFromRequest(r)
	if !ok {
		writeJSON(w, http.StatusOK, sessionInfo{Connected: false})
		return
	}
	writeJSON(w, http.StatusOK, infoOf(c))
}

// ---------- сводка и журнал ----------

// handleOverview — GET /api/overview: сводка по серверу (версия Docker, число контейнеров, диск).
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	ov, err := docker.New(c).Overview(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"overview": ov, "session": infoOf(c)})
}

// handleJournal — GET /api/journal: журнал действий с фильтрами и постраничным выводом.
// Параметры: page, perPage, q (поиск), action, status (ok|error), from, to (время RFC3339).
func (s *Server) handleJournal(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	q := r.URL.Query()
	f := journal.Filter{Query: q.Get("q"), Action: q.Get("action"), Status: q.Get("status")}
	if f.Status != "" && f.Status != "ok" && f.Status != "error" {
		s.fail(w, fmt.Errorf("%w: status должен быть ok или error", validate.ErrInvalid))
		return
	}
	var err error
	if f.Page, err = intParam(q.Get("page")); err == nil {
		f.PerPage, err = intParam(q.Get("perPage"))
	}
	if err == nil && q.Get("from") != "" {
		f.From, err = time.Parse(time.RFC3339, q.Get("from"))
	}
	if err == nil && q.Get("to") != "" {
		f.To, err = time.Parse(time.RFC3339, q.Get("to"))
	}
	if err != nil {
		s.fail(w, fmt.Errorf("%w: некорректный параметр фильтра журнала", validate.ErrInvalid))
		return
	}
	page, qerr := s.journal.Query(r.Context(), serverKey(c), f)
	if qerr != nil {
		s.log.Error("journal query", "err", qerr)
		writeError(w, http.StatusInternalServerError, "journal_unavailable", "Журнал недоступен (проверьте подключение к базе данных).", nil)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// intParam разбирает необязательный числовой параметр (пусто → 0).
func intParam(v string) (int, error) {
	if v == "" {
		return 0, nil
	}
	return strconv.Atoi(v)
}

// handleSearchImages — GET /api/images/search?q=nginx: поиск образов в Docker Hub.
func (s *Server) handleSearchImages(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	list, err := docker.New(c).SearchImages(ctx, r.URL.Query().Get("q"), 25)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// ---------- контейнеры ----------

// handleContainers — GET /api/containers: список контейнеров.
func (s *Server) handleContainers(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	list, err := docker.New(c).ListContainers(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// handleRunContainer — POST /api/containers: запуск нового контейнера (docker run -d).
func (s *Server) handleRunContainer(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	var opts docker.RunOptions
	if err := decode(r, &opts); err != nil {
		s.fail(w, err)
		return
	}
	// Создание контейнера может включать скачивание образа — даём больше времени.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	id, err := docker.New(c).RunContainer(ctx, opts)
	s.record(c, "run", opts.Image, err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// handleInspectContainer — GET /api/containers/{id}: подробные данные контейнера (docker inspect).
func (s *Server) handleInspectContainer(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	raw, err := docker.New(c).InspectContainer(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
}

// handleContainerAction — POST /api/containers/{id}/{action}: start, stop, restart, pause, unpause.
func (s *Server) handleContainerAction(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	action, id := r.PathValue("action"), r.PathValue("id")
	err := docker.New(c).ContainerAction(ctx, action, id)
	s.record(c, action, id, err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRemoveContainer — DELETE /api/containers/{id}: удаление контейнера.
func (s *Server) handleRemoveContainer(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	id := r.PathValue("id")
	err := docker.New(c).RemoveContainer(ctx, id, r.URL.Query().Get("force") == "true")
	s.record(c, "remove", id, err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// tailParam — читает параметр ?tail= (сколько последних строк лога показать).
func tailParam(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	return n
}

// handleLogs — GET .../logs: последние строки лога одним ответом.
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	out, err := docker.New(c).Logs(ctx, r.PathValue("id"), tailParam(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"logs": out})
}

// handleStats — GET .../stats: нагрузка контейнера (CPU, память, сеть).
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	st, err := docker.New(c).Stats(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleLogStream отдаёт журнал контейнера потоком Server-Sent Events:
// браузер читает его через EventSource, новые строки приходят по мере появления.
func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	id := r.PathValue("id")
	if err := validate.ContainerRef(id); err != nil {
		s.fail(w, err)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "Потоковая передача не поддерживается.", nil)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // не буферизовать ответ в nginx
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ": connected\n\n")
	fl.Flush()

	sw := &sseWriter{w: w, fl: fl, touch: c.Touch}
	err := docker.New(c).StreamLogs(r.Context(), id, tailParam(r), sw)
	sw.flushRest()
	if err != nil && r.Context().Err() == nil {
		fmt.Fprintf(w, "event: error\ndata: %s\n\n", strings.ReplaceAll(err.Error(), "\n", " "))
	}
	_, _ = io.WriteString(w, "event: end\ndata: \n\n")
	fl.Flush()
}

// sseWriter режет поток на строки и отправляет каждую как событие SSE.
type sseWriter struct {
	w     io.Writer
	fl    http.Flusher
	touch func()
	buf   []byte
}

// Write — принимает кусок вывода команды, режет на строки и отправляет каждую как SSE-событие.
func (s *sseWriter) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	for {
		i := indexByte(s.buf, '\n')
		if i < 0 {
			break
		}
		s.emit(strings.TrimRight(string(s.buf[:i]), "\r"))
		s.buf = s.buf[i+1:]
	}
	s.fl.Flush()
	s.touch()
	return len(p), nil
}

// flushRest — отправляет последний кусок, если он не заканчивался переводом строки.
func (s *sseWriter) flushRest() {
	if len(s.buf) > 0 {
		s.emit(strings.TrimRight(string(s.buf), "\r\n"))
		s.buf = nil
		s.fl.Flush()
	}
}

// emit — формат SSE: строка «data: ...» и пустая строка-разделитель.
func (s *sseWriter) emit(line string) { fmt.Fprintf(s.w, "data: %s\n\n", line) }

// indexByte — позиция символа в байтах (-1, если нет).
func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// ---------- образы ----------

// handleImages — GET /api/images: список образов.
func (s *Server) handleImages(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	list, err := docker.New(c).ListImages(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

type refRequest struct {
	Ref string `json:"ref"`
	All bool   `json:"all"`
}

// handlePullImage — POST /api/images/pull: скачать образ.
func (s *Server) handlePullImage(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	var req refRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute) // загрузка может быть долгой
	defer cancel()
	out, err := docker.New(c).PullImage(ctx, req.Ref)
	s.record(c, "pull", req.Ref, err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": out})
}

// handleRemoveImage — DELETE /api/images?ref=: удалить образ.
func (s *Server) handleRemoveImage(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	ref := r.URL.Query().Get("ref")
	err := docker.New(c).RemoveImage(ctx, ref, r.URL.Query().Get("force") == "true")
	s.record(c, "rmi", ref, err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePruneImages — POST /api/images/prune: удалить неиспользуемые образы.
func (s *Server) handlePruneImages(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	var req refRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	out, err := docker.New(c).PruneImages(ctx, req.All)
	s.record(c, "image prune", "", err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": out})
}

// ---------- тома ----------

// handleVolumes — GET /api/volumes: список томов и кто их использует.
func (s *Server) handleVolumes(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	list, err := docker.New(c).ListVolumes(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// handleCreateVolume — POST /api/volumes: создать том.
func (s *Server) handleCreateVolume(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	err := docker.New(c).CreateVolume(ctx, req.Name)
	s.record(c, "volume create", req.Name, err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true})
}

// handleRemoveVolume — DELETE /api/volumes/{name}: удалить том.
func (s *Server) handleRemoveVolume(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	name := r.PathValue("name")
	err := docker.New(c).RemoveVolume(ctx, name, r.URL.Query().Get("force") == "true")
	s.record(c, "volume rm", name, err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePruneVolumes — POST /api/volumes/prune: удалить неиспользуемые тома.
func (s *Server) handlePruneVolumes(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	ctx, cancel := s.cmdCtx(r)
	defer cancel()
	out, err := docker.New(c).PruneVolumes(ctx)
	s.record(c, "volume prune", "", err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": out})
}

// ---------- проброс портов ----------

// handleTunnels — GET /api/tunnels: активные туннели со статистикой.
func (s *Server) handleTunnels(w http.ResponseWriter, _ *http.Request, c *sshpool.Conn) {
	writeJSON(w, http.StatusOK, c.Tunnels())
}

// handleOpenTunnel — POST /api/tunnels: открыть туннель (локальный порт → адрес на стороне сервера).
func (s *Server) handleOpenTunnel(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	var req struct {
		LocalPort  int    `json:"localPort"`
		RemoteHost string `json:"remoteHost"`
		RemotePort int    `json:"remotePort"`
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, err)
		return
	}
	req.RemoteHost = strings.TrimSpace(req.RemoteHost)
	if req.RemoteHost == "" {
		req.RemoteHost = "127.0.0.1" // порт на самом сервере
	}
	if err := firstErr(validate.HostName(req.RemoteHost), validate.Port(req.RemotePort, 1)); err != nil {
		s.fail(w, err)
		return
	}
	if req.LocalPort != 0 {
		if err := validate.Port(req.LocalPort, 1024); err != nil {
			s.fail(w, err)
			return
		}
	}
	info, err := c.OpenTunnel(req.LocalPort, req.RemoteHost, req.RemotePort)
	s.record(c, "tunnel open", net.JoinHostPort(req.RemoteHost, strconv.Itoa(req.RemotePort)), err)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

// handleCloseTunnel — DELETE /api/tunnels/{id}: закрыть туннель.
func (s *Server) handleCloseTunnel(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || !c.CloseTunnel(id) {
		writeError(w, http.StatusNotFound, "not_found", "Туннель не найден.", nil)
		return
	}
	s.record(c, "tunnel close", strconv.Itoa(id), nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
