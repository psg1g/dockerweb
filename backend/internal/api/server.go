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

	jmu      sync.Mutex
	journals map[string]*journal.Journal
}

// New создаёт сервер. Журналы действий освобождаются при закрытии соединения.
func New(cfg config.Config, pool *sshpool.Pool, log *slog.Logger) *Server {
	s := &Server{
		cfg: cfg, pool: pool, log: log,
		limiter:  newRateLimiter(cfg.LoginRatePerMin, time.Minute),
		journals: map[string]*journal.Journal{},
	}
	pool.OnClose = func(id string) {
		s.jmu.Lock()
		delete(s.journals, id)
		s.jmu.Unlock()
	}
	return s
}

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
	mux.HandleFunc("POST /api/images/pull", s.session(s.handlePullImage))
	mux.HandleFunc("POST /api/images/prune", s.session(s.handlePruneImages))
	mux.HandleFunc("DELETE /api/images", s.session(s.handleRemoveImage))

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
	h = originGuard(s.cfg.AllowedOrigins, h)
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

func (s *Server) connFromRequest(r *http.Request) (*sshpool.Conn, bool) {
	ck, err := r.Cookie(cookieName)
	if err != nil || ck.Value == "" {
		return nil, false
	}
	return s.pool.Get(ck.Value)
}

func (s *Server) setCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/",
		HttpOnly: true, // JavaScript страницы не может прочитать идентификатор сеанса
		Secure:   s.cfg.CookieSecure, SameSite: s.cfg.CookieSameSite,
	})
}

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

func infoOf(c *sshpool.Conn) sessionInfo {
	st := c.Status()
	return sessionInfo{
		Connected: true, Host: c.Host, Port: c.Port, Username: c.Username,
		State: string(st.State), LastError: st.LastError, ConnectedAt: c.ConnectedAt, LastActivity: st.LastActivity,
	}
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: тело запроса не является корректным JSON", validate.ErrInvalid)
	}
	return nil
}

func (s *Server) cmdCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), s.cfg.CommandTimeout)
}

// record добавляет запись в журнал действий этого сеанса.
func (s *Server) record(c *sshpool.Conn, action, object string, err error) {
	s.jmu.Lock()
	j := s.journals[c.ID]
	if j == nil {
		j = journal.New(200)
		s.journals[c.ID] = j
	}
	s.jmu.Unlock()
	e := journal.Entry{Action: action, Object: object, Success: err == nil}
	if err != nil {
		e.Message = err.Error()
	}
	j.Add(e)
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

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if c, ok := s.connFromRequest(r); ok {
		s.pool.Close(c.ID)
	}
	s.clearCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"connected": false})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connFromRequest(r)
	if !ok {
		writeJSON(w, http.StatusOK, sessionInfo{Connected: false})
		return
	}
	writeJSON(w, http.StatusOK, infoOf(c))
}

// ---------- сводка и журнал ----------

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

func (s *Server) handleJournal(w http.ResponseWriter, _ *http.Request, c *sshpool.Conn) {
	s.jmu.Lock()
	j := s.journals[c.ID]
	s.jmu.Unlock()
	items := []journal.Entry{}
	if j != nil {
		items = j.List()
	}
	writeJSON(w, http.StatusOK, items)
}

// ---------- контейнеры ----------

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

func tailParam(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	return n
}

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

func (s *sseWriter) flushRest() {
	if len(s.buf) > 0 {
		s.emit(strings.TrimRight(string(s.buf), "\r\n"))
		s.buf = nil
		s.fl.Flush()
	}
}

func (s *sseWriter) emit(line string) { fmt.Fprintf(s.w, "data: %s\n\n", line) }

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// ---------- образы ----------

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

func (s *Server) handleTunnels(w http.ResponseWriter, _ *http.Request, c *sshpool.Conn) {
	writeJSON(w, http.StatusOK, c.Tunnels())
}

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

func (s *Server) handleCloseTunnel(w http.ResponseWriter, r *http.Request, c *sshpool.Conn) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || !c.CloseTunnel(id) {
		writeError(w, http.StatusNotFound, "not_found", "Туннель не найден.", nil)
		return
	}
	s.record(c, "tunnel close", strconv.Itoa(id), nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
