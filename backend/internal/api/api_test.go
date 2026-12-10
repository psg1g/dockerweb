package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/psg1g/dockerweb/backend/internal/config"
	"github.com/psg1g/dockerweb/backend/internal/journal"
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
)

const origin = "http://localhost:5173"

// fakeClient имитирует сервер: на разные docker-команды отвечает заготовками.
type fakeClient struct{ cmds []string }

func (f *fakeClient) Exec(_ context.Context, cmd string) (sshpool.ExecResult, error) {
	f.cmds = append(f.cmds, cmd)
	switch {
	case strings.Contains(cmd, "'version'"):
		return sshpool.ExecResult{Stdout: "27.0.1\n"}, nil
	case strings.Contains(cmd, "'ps'") && strings.Contains(cmd, "json"):
		return sshpool.ExecResult{Stdout: `{"ID":"abc","Names":"web","Image":"nginx","Command":"\"nginx\"","CreatedAt":"x","Status":"Up 1 hour","State":"running","Ports":"80/tcp","Mounts":"","Networks":"bridge"}` + "\n"}, nil
	case strings.Contains(cmd, `printf %s "$HOME"`):
		return sshpool.ExecResult{Stdout: "/home/tester"}, nil
	case strings.Contains(cmd, "echo dockerfile"):
		return sshpool.ExecResult{Stdout: "dockerfile\n"}, nil
	case strings.Contains(cmd, "'run'"):
		return sshpool.ExecResult{Stdout: "abcdef0123456789\n"}, nil
	case strings.Contains(cmd, "'search'"):
		return sshpool.ExecResult{Stdout: `{"Description":"Official build of Nginx.","IsAutomated":"","IsOfficial":"[OK]","Name":"nginx","StarCount":"21000"}` + "\n" +
			`{"Description":"Unprivileged nginx","IsAutomated":"","IsOfficial":"","Name":"nginxinc/nginx-unprivileged","StarCount":"150"}` + "\n"}, nil
	case strings.Contains(cmd, "'rm'") && strings.Contains(cmd, "'missing'"):
		return sshpool.ExecResult{ExitCode: 1, Stderr: "Error response from daemon: No such container: missing"}, nil
	}
	return sshpool.ExecResult{}, nil
}
func (f *fakeClient) Stream(_ context.Context, _ string, w io.Writer) error {
	_, _ = w.Write([]byte("first line\nsecond"))
	_, _ = w.Write([]byte(" line\n"))
	return nil
}
func (f *fakeClient) Run(_ context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	f.cmds = append(f.cmds, cmd)
	if stdin != nil {
		_, _ = io.Copy(io.Discard, stdin)
	}
	_, err := out.Write([]byte("ran\n"))
	return 0, err
}
func (f *fakeClient) Dial(string, string) (net.Conn, error) { return nil, io.EOF }
func (f *fakeClient) Ping() error                           { return nil }
func (f *fakeClient) Close() error                          { return nil }

func fakeDial(_ context.Context, p sshpool.ConnectParams) (sshpool.Client, error) {
	switch {
	case p.Password == "bad":
		return nil, sshpool.ErrAuth
	case p.Host == "newhost" && p.TrustFingerprint == "":
		return nil, &sshpool.HostKeyError{Kind: "unknown", HostPort: "newhost:22", KeyType: "ssh-ed25519", Fingerprint: "SHA256:xyz"}
	case p.Host == "down":
		return nil, sshpool.ErrConnect
	}
	return &fakeClient{}, nil
}

// newServer поднимает тестовый сервер. Необязательные функции после mutate настраивают сам Server.
func newServer(t *testing.T, mutate func(*config.Config), opts ...func(*Server)) (*httptest.Server, *sshpool.Pool) {
	t.Helper()
	cfg := config.Config{
		AllowedOrigins: []string{origin}, CookieSameSite: http.SameSiteLaxMode,
		CommandTimeout: 5 * time.Second, DialTimeout: time.Second, LoginRatePerMin: 100, MaxConnections: 5,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := sshpool.New(fakeDial, sshpool.Config{MaxConns: cfg.MaxConnections}, log)
	api := New(cfg, pool, log)
	for _, o := range opts {
		o(api)
	}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(func() { srv.Close(); pool.CloseAll() })
	return srv, pool
}

// client возвращает http.Client, который запоминает cookie (как браузер).
func client(t *testing.T) *http.Client {
	t.Helper()
	jar, _ := newJar()
	return &http.Client{Jar: jar}
}

func do(t *testing.T, c *http.Client, method, url, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func errCode(t *testing.T, body string) string {
	t.Helper()
	var e errorBody
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("не JSON-ошибка: %s", body)
	}
	return e.Error.Code
}

const goodLogin = `{"host":"srv","port":22,"username":"root","authType":"password","password":"secret"}`

func connect(t *testing.T, srv *httptest.Server, c *http.Client) {
	t.Helper()
	resp, body := do(t, c, "POST", srv.URL+"/api/connect", goodLogin, map[string]string{"Origin": origin})
	if resp.StatusCode != 200 {
		t.Fatalf("connect: %d %s", resp.StatusCode, body)
	}
}

func TestCORSPreflight(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := &http.Client{}

	resp, _ := do(t, c, "OPTIONS", srv.URL+"/api/containers/web/stop", "", map[string]string{
		"Origin": origin, "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "content-type",
	})
	if resp.StatusCode != 204 {
		t.Fatalf("preflight status %d", resp.StatusCode)
	}
	h := resp.Header
	if h.Get("Access-Control-Allow-Origin") != origin || h.Get("Access-Control-Allow-Credentials") != "true" ||
		!strings.Contains(h.Get("Access-Control-Allow-Methods"), "DELETE") || h.Get("Access-Control-Allow-Headers") != "Content-Type" {
		t.Fatalf("неверные CORS-заголовки: %v", h)
	}
	if !strings.Contains(h.Get("Vary"), "Origin") {
		t.Error("нет Vary: Origin")
	}

	// Чужой источник: заголовков разрешения быть не должно.
	resp, _ = do(t, c, "OPTIONS", srv.URL+"/api/containers", "", map[string]string{
		"Origin": "http://evil.example", "Access-Control-Request-Method": "POST",
	})
	if resp.Header.Get("Access-Control-Allow-Origin") != "" || resp.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("чужому Origin нельзя выдавать разрешение: %v", resp.Header)
	}
}

func TestCORSOnActualResponse(t *testing.T) {
	srv, _ := newServer(t, nil)
	resp, _ := do(t, &http.Client{}, "GET", srv.URL+"/api/health", "", map[string]string{"Origin": origin})
	if resp.Header.Get("Access-Control-Allow-Origin") != origin {
		t.Fatal("в обычном ответе должен быть Access-Control-Allow-Origin")
	}
	resp, _ = do(t, &http.Client{}, "GET", srv.URL+"/api/health", "", map[string]string{"Origin": "http://evil.example"})
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("чужому Origin заголовок выдавать нельзя")
	}
}

func TestSessionFlow(t *testing.T) {
	srv, pool := newServer(t, nil)
	c := client(t)

	if resp, body := do(t, c, "GET", srv.URL+"/api/containers", "", nil); resp.StatusCode != 401 || errCode(t, body) != "no_session" {
		t.Fatalf("без сеанса ожидали 401 no_session: %d %s", resp.StatusCode, body)
	}

	resp, body := do(t, c, "POST", srv.URL+"/api/connect", goodLogin, map[string]string{"Origin": origin})
	if resp.StatusCode != 200 {
		t.Fatalf("connect: %d %s", resp.StatusCode, body)
	}
	var ck *http.Cookie
	for _, x := range resp.Cookies() {
		if x.Name == cookieName {
			ck = x
		}
	}
	if ck == nil || !ck.HttpOnly || ck.Value == "" {
		t.Fatalf("cookie сеанса должна быть HttpOnly: %+v", ck)
	}
	if strings.Contains(body, "secret") {
		t.Fatal("пароль не должен попадать в ответ")
	}
	if pool.Len() != 1 {
		t.Fatal("соединение должно быть в пуле")
	}

	resp, body = do(t, c, "GET", srv.URL+"/api/containers", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"name":"web"`) || !strings.Contains(body, `"state":"running"`) {
		t.Fatalf("список контейнеров: %d %s", resp.StatusCode, body)
	}
	if _, body = do(t, c, "GET", srv.URL+"/api/session", "", nil); !strings.Contains(body, `"connected":true`) {
		t.Fatalf("session: %s", body)
	}

	do(t, c, "POST", srv.URL+"/api/disconnect", "", map[string]string{"Origin": origin})
	if pool.Len() != 0 {
		t.Fatal("после disconnect соединение должно закрыться")
	}
	if resp, _ = do(t, c, "GET", srv.URL+"/api/containers", "", nil); resp.StatusCode != 401 {
		t.Fatalf("после disconnect ожидали 401, получили %d", resp.StatusCode)
	}
}

func TestConnectErrors(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := &http.Client{}
	h := map[string]string{"Origin": origin}
	cases := []struct {
		name, body string
		status     int
		code       string
	}{
		{"неверный пароль", `{"host":"srv","username":"u","authType":"password","password":"bad"}`, 401, "auth_failed"},
		{"ключ не подтверждён", `{"host":"newhost","username":"u","authType":"password","password":"p"}`, 409, "host_key_unknown"},
		{"сервер недоступен", `{"host":"down","username":"u","authType":"password","password":"p"}`, 502, "connect_failed"},
		{"пустой пароль", `{"host":"srv","username":"u","authType":"password"}`, 400, "invalid_request"},
		{"плохой host", `{"host":"a;b","username":"u","authType":"password","password":"p"}`, 400, "invalid_request"},
		{"плохой порт", `{"host":"srv","port":70000,"username":"u","authType":"password","password":"p"}`, 400, "invalid_request"},
		{"не JSON", `not json`, 400, "invalid_request"},
	}
	for _, tc := range cases {
		resp, body := do(t, c, "POST", srv.URL+"/api/connect", tc.body, h)
		if resp.StatusCode != tc.status || errCode(t, body) != tc.code {
			t.Errorf("%s: %d %s", tc.name, resp.StatusCode, body)
		}
	}
	// В ответе об ошибке подтверждения ключа должен быть отпечаток.
	_, body := do(t, c, "POST", srv.URL+"/api/connect", cases[1].body, h)
	if !strings.Contains(body, "SHA256:xyz") {
		t.Errorf("в ответе нет отпечатка: %s", body)
	}
}

func TestOriginGuardBlocksCSRF(t *testing.T) {
	srv, pool := newServer(t, nil)
	resp, body := do(t, &http.Client{}, "POST", srv.URL+"/api/connect", goodLogin, map[string]string{"Origin": "http://evil.example"})
	if resp.StatusCode != 403 || errCode(t, body) != "bad_origin" || pool.Len() != 0 {
		t.Fatalf("запрос с чужого Origin должен блокироваться: %d %s", resp.StatusCode, body)
	}
	// curl и тесты без Origin — допустимы.
	if resp, _ := do(t, &http.Client{}, "POST", srv.URL+"/api/connect", goodLogin, nil); resp.StatusCode != 200 {
		t.Fatalf("запрос без Origin: %d", resp.StatusCode)
	}
}

func TestRateLimitOnConnect(t *testing.T) {
	srv, _ := newServer(t, func(c *config.Config) { c.LoginRatePerMin = 3 })
	c := &http.Client{}
	bad := `{"host":"srv","username":"u","authType":"password","password":"bad"}`
	for i := 0; i < 3; i++ {
		if resp, _ := do(t, c, "POST", srv.URL+"/api/connect", bad, nil); resp.StatusCode != 401 {
			t.Fatalf("попытка %d: %d", i, resp.StatusCode)
		}
	}
	resp, body := do(t, c, "POST", srv.URL+"/api/connect", bad, nil)
	if resp.StatusCode != 429 || errCode(t, body) != "too_many_attempts" {
		t.Fatalf("ожидали 429: %d %s", resp.StatusCode, body)
	}
}

func TestInjectionAttemptsRejected(t *testing.T) {
	srv, pool := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	conn, _ := poolFirst(pool)
	before := len(fakeOf(t, conn).cmds)

	for _, id := range []string{"x%3Bid", "%24%28id%29", "a%20b"} {
		resp, body := do(t, c, "POST", srv.URL+"/api/containers/"+id+"/stop", "", map[string]string{"Origin": origin})
		if resp.StatusCode != 400 || errCode(t, body) != "invalid_request" {
			t.Errorf("id %s: %d %s", id, resp.StatusCode, body)
		}
	}
	if len(fakeOf(t, conn).cmds) != before {
		t.Fatal("вредоносные значения не должны доходить до сервера")
	}
}

func TestDockerErrorMapping(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	resp, body := do(t, c, "DELETE", srv.URL+"/api/containers/missing", "", map[string]string{"Origin": origin})
	if resp.StatusCode != 404 || errCode(t, body) != "docker_not_found" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	// Ошибка попадает в журнал действий.
	_, body = do(t, c, "GET", srv.URL+"/api/journal", "", nil)
	if !strings.Contains(body, `"action":"remove"`) || !strings.Contains(body, `"success":false`) {
		t.Fatalf("журнал: %s", body)
	}
}

func TestTunnelEndpoints(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	h := map[string]string{"Origin": origin}

	resp, body := do(t, c, "POST", srv.URL+"/api/tunnels", `{"remoteHost":"127.0.0.1","remotePort":8080}`, h)
	if resp.StatusCode != 201 {
		t.Fatalf("создание туннеля: %d %s", resp.StatusCode, body)
	}
	var info sshpool.TunnelInfo
	_ = json.Unmarshal([]byte(body), &info)
	if info.ID == 0 || info.LocalPort == 0 {
		t.Fatalf("%+v", info)
	}
	if _, body = do(t, c, "GET", srv.URL+"/api/tunnels", "", nil); !strings.Contains(body, `"remotePort":8080`) {
		t.Fatalf("список: %s", body)
	}
	if resp, _ = do(t, c, "POST", srv.URL+"/api/tunnels", `{"remotePort":0}`, h); resp.StatusCode != 400 {
		t.Fatalf("порт 0 должен отклоняться: %d", resp.StatusCode)
	}
	if resp, _ = do(t, c, "POST", srv.URL+"/api/tunnels", `{"localPort":80,"remotePort":80}`, h); resp.StatusCode != 400 {
		t.Fatalf("привилегированный локальный порт должен отклоняться: %d", resp.StatusCode)
	}
	if resp, _ = do(t, c, "DELETE", srv.URL+"/api/tunnels/1", "", h); resp.StatusCode != 200 {
		t.Fatalf("закрытие: %d", resp.StatusCode)
	}
	if resp, _ = do(t, c, "DELETE", srv.URL+"/api/tunnels/1", "", h); resp.StatusCode != 404 {
		t.Fatalf("повторное закрытие: %d", resp.StatusCode)
	}
}

func TestLogStreamSSE(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	resp, body := do(t, c, "GET", srv.URL+"/api/containers/web/logs/stream?tail=10", "", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{"data: first line\n\n", "data: second line\n\n", "event: end"} {
		if !strings.Contains(body, want) {
			t.Errorf("в потоке нет %q:\n%s", want, body)
		}
	}
}

func TestUnknownAPIRoute(t *testing.T) {
	srv, _ := newServer(t, nil)
	resp, body := do(t, &http.Client{}, "GET", srv.URL+"/api/nope", "", nil)
	if resp.StatusCode != 404 || errCode(t, body) != "not_found" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestBodyTooLarge(t *testing.T) {
	srv, _ := newServer(t, nil)
	big := `{"host":"srv","username":"u","authType":"key","privateKey":"` + strings.Repeat("A", 2<<20) + `"}`
	resp, _ := do(t, &http.Client{}, "POST", srv.URL+"/api/connect", big, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("слишком большое тело должно отклоняться: %d", resp.StatusCode)
	}
}

var _ = bytes.NewReader

func TestImageSearchEndpoint(t *testing.T) {
	srv, pool := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	resp, body := do(t, c, "GET", srv.URL+"/api/images/search?q=nginx", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"name":"nginx"`) || !strings.Contains(body, `"official":true`) || !strings.Contains(body, `"stars":21000`) {
		t.Fatalf("поиск: %d %s", resp.StatusCode, body)
	}
	// Некорректный запрос отклоняется до выполнения команды на сервере.
	conn, _ := poolFirst(pool)
	before := len(fakeOf(t, conn).cmds)
	for _, bad := range []string{"", "a;b", "$(id)", "a b", "-x"} {
		resp, body = do(t, c, "GET", srv.URL+"/api/images/search?q="+url.QueryEscape(bad), "", nil)
		if resp.StatusCode != 400 {
			t.Fatalf("q=%q: ожидали 400, получили %d %s", bad, resp.StatusCode, body)
		}
	}
	if len(fakeOf(t, conn).cmds) != before {
		t.Fatal("плохой запрос не должен доходить до сервера")
	}
}

func TestJournalFiltersAndPaging(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	hdr := map[string]string{"Origin": origin}
	// В журнале уже есть запись connect (вход), затем 5 успешных действий и 1 ошибка.
	for i := 0; i < 5; i++ {
		do(t, c, "POST", srv.URL+"/api/containers/web/stop", "", hdr)
	}
	do(t, c, "DELETE", srv.URL+"/api/containers/missing", "", hdr) // 1 ошибка

	var page struct {
		Items   []map[string]any `json:"items"`
		Total   int              `json:"total"`
		Page    int              `json:"page"`
		Pages   int              `json:"pages"`
		Actions []string         `json:"actions"`
	}
	get := func(qs string) int {
		resp, body := do(t, c, "GET", srv.URL+"/api/journal"+qs, "", nil)
		page = struct {
			Items   []map[string]any `json:"items"`
			Total   int              `json:"total"`
			Page    int              `json:"page"`
			Pages   int              `json:"pages"`
			Actions []string         `json:"actions"`
		}{}
		if resp.StatusCode == 200 {
			if err := json.Unmarshal([]byte(body), &page); err != nil {
				t.Fatalf("%v: %s", err, body)
			}
		}
		return resp.StatusCode
	}
	if get("") != 200 || page.Total != 7 || len(page.Items) != 7 || page.Pages != 1 {
		t.Fatalf("без фильтров: %+v", page)
	}
	if get("?perPage=4") != 200 || len(page.Items) != 4 || page.Pages != 2 {
		t.Fatalf("пагинация: %+v", page)
	}
	if get("?perPage=4&page=2") != 200 || len(page.Items) != 3 || page.Page != 2 {
		t.Fatalf("вторая страница: %+v", page)
	}
	if get("?status=error") != 200 || page.Total != 1 || page.Items[0]["action"] != "remove" {
		t.Fatalf("фильтр по ошибкам: %+v", page)
	}
	if get("?status=ok&action=stop") != 200 || page.Total != 5 {
		t.Fatalf("фильтр действия: %+v", page)
	}
	if get("?q=MISSING") != 200 || page.Total != 1 {
		t.Fatalf("поиск по тексту: %+v", page)
	}
	if len(page.Actions) != 3 { // connect, remove, stop
		t.Fatalf("список действий: %v", page.Actions)
	}
	if get("?from=2999-01-01T00:00:00Z") != 200 || page.Total != 0 || page.Pages != 1 {
		t.Fatalf("диапазон дат: %+v", page)
	}
	for _, bad := range []string{"?page=x", "?status=maybe", "?from=вчера", "?perPage=1.5"} {
		if code := get(bad); code != 400 {
			t.Fatalf("%s: ожидали 400, получили %d", bad, code)
		}
	}
}

// failingStore имитирует недоступную базу данных.
type failingStore struct{}

func (failingStore) Add(context.Context, string, journal.Entry) error { return errors.New("db down") }
func (failingStore) Query(context.Context, string, journal.Filter) (journal.Page, error) {
	return journal.Page{}, errors.New("db down")
}
func (failingStore) Close(context.Context) error { return nil }

func TestJournalStoreFailureDoesNotBreakActions(t *testing.T) {
	srv, _ := newServer(t, nil, func(s *Server) { s.SetJournal(failingStore{}) })
	c := client(t)
	connect(t, srv, c)
	// Действие выполняется, даже если журнал не смог сохранить запись.
	resp, body := do(t, c, "POST", srv.URL+"/api/containers/web/stop", "", map[string]string{"Origin": origin})
	if resp.StatusCode != 200 {
		t.Fatalf("действие должно пройти: %d %s", resp.StatusCode, body)
	}
	// А чтение журнала сообщает о недоступности БД, не раскрывая подробностей.
	resp, body = do(t, c, "GET", srv.URL+"/api/journal", "", nil)
	if resp.StatusCode != 500 || errCode(t, body) != "journal_unavailable" || strings.Contains(body, "db down") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

// ---------- развёртывание ----------

// multipartBody собирает форму загрузки: текстовые поля и (необязательно) файл.
func multipartBody(t *testing.T, fields map[string]string, filename string, file []byte) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if filename != "" {
		fw, _ := mw.CreateFormFile("file", filename)
		_, _ = fw.Write(file)
	}
	_ = mw.Close()
	return buf.String(), mw.FormDataContentType()
}

func zipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for n, body := range files {
		w, _ := zw.Create(n)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	return b.Bytes()
}

func postDeploy(t *testing.T, c *http.Client, srv *httptest.Server, fields map[string]string, filename string, file []byte) (*http.Response, string) {
	body, ctype := multipartBody(t, fields, filename, file)
	return do(t, c, "POST", srv.URL+"/api/deploy", body, map[string]string{"Origin": origin, "Content-Type": ctype})
}

func TestDeployUploadStreamsProgress(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	z := zipBytes(t, map[string]string{"app/Dockerfile": "FROM alpine", "app/hello.txt": "hi"})
	resp, body := postDeploy(t, c, srv, map[string]string{"name": "demo", "source": "upload", "ports": "8080:80", "replace": "true"}, "app.zip", z)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "▶ Загрузка проекта на сервер") || !strings.Contains(body, "✔ Готово") {
		t.Fatalf("ход выполнения: %s", body)
	}
	last := body[strings.LastIndex(strings.TrimSpace(body), "\n")+1:]
	if !strings.HasPrefix(last, "::result ") || !strings.Contains(last, `"mode":"dockerfile"`) || !strings.Contains(last, `"container":"demo"`) {
		t.Fatalf("итоговая строка: %q", last)
	}
	// Развёртывание попадает в журнал.
	_, jb := do(t, c, "GET", srv.URL+"/api/journal?action=deploy", "", nil)
	if !strings.Contains(jb, `"action":"deploy"`) || !strings.Contains(jb, "demo (dockerfile)") || !strings.Contains(jb, `"success":true`) {
		t.Fatalf("журнал: %s", jb)
	}
}

func TestDeployGitSource(t *testing.T) {
	srv, pool := newServer(t, nil)
	c := client(t)
	connect(t, srv, c)
	resp, body := postDeploy(t, c, srv, map[string]string{"name": "site", "source": "git", "gitUrl": "https://github.com/psg1g/dockerweb.git", "gitBranch": "main"}, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "::result ") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	conn, _ := poolFirst(pool)
	joined := strings.Join(fakeOf(t, conn).cmds, "\n")
	if !strings.Contains(joined, "'--branch' 'main'") {
		t.Fatalf("команды: %s", joined)
	}
}

func TestDeployValidationErrors(t *testing.T) {
	srv, pool := newServer(t, func(c *config.Config) { c.DeployMaxMB = 1 })
	c := client(t)
	connect(t, srv, c)
	conn, _ := poolFirst(pool)
	before := len(fakeOf(t, conn).cmds)
	good := zipBytes(t, map[string]string{"Dockerfile": "FROM alpine"})
	cases := []struct {
		name   string
		fields map[string]string
		file   string
		data   []byte
		status int
		code   string
	}{
		{"плохое имя", map[string]string{"name": "Bad;Name", "source": "upload"}, "a.zip", good, 400, "invalid_request"},
		{"нет файла", map[string]string{"name": "ok", "source": "upload"}, "", nil, 400, "invalid_request"},
		{"битый zip", map[string]string{"name": "ok", "source": "upload"}, "a.zip", []byte("nope"), 400, "invalid_request"},
		{"неверный тип файла", map[string]string{"name": "ok", "source": "upload"}, "a.exe", []byte("MZ"), 400, "invalid_request"},
		{"обход пути", map[string]string{"name": "ok", "source": "upload"}, "a.zip", zipBytes(t, map[string]string{"../evil": "x"}), 400, "invalid_request"},
		{"http вместо https", map[string]string{"name": "ok", "source": "git", "gitUrl": "http://github.com/u/r"}, "", nil, 400, "invalid_request"},
		{"инъекция в адресе", map[string]string{"name": "ok", "source": "git", "gitUrl": "https://x.com/a;id"}, "", nil, 400, "invalid_request"},
		{"плохой порт", map[string]string{"name": "ok", "source": "upload", "ports": "abc"}, "a.zip", good, 400, "invalid_request"},
		{"слишком большой", map[string]string{"name": "ok", "source": "upload"}, "a.zip", bytes.Repeat([]byte("A"), 3<<20), 413, "too_large"},
	}
	for _, tc := range cases {
		resp, body := postDeploy(t, c, srv, tc.fields, tc.file, tc.data)
		if resp.StatusCode != tc.status || errCode(t, body) != tc.code {
			t.Errorf("%s: ожидали %d %s, получили %d %s", tc.name, tc.status, tc.code, resp.StatusCode, body)
		}
	}
	if len(fakeOf(t, conn).cmds) != before {
		t.Fatal("отклонённые запросы не должны доходить до сервера")
	}
}

func TestDeployBlocksForeignOriginAndNeedsSession(t *testing.T) {
	srv, _ := newServer(t, nil)
	c := client(t)
	body, ctype := multipartBody(t, map[string]string{"name": "x"}, "", nil)
	if resp, _ := do(t, c, "POST", srv.URL+"/api/deploy", body, map[string]string{"Origin": origin, "Content-Type": ctype}); resp.StatusCode != 401 {
		t.Fatalf("без сеанса: %d", resp.StatusCode)
	}
	connect(t, srv, c)
	if resp, b := do(t, c, "POST", srv.URL+"/api/deploy", body, map[string]string{"Origin": "http://evil.example", "Content-Type": ctype}); resp.StatusCode != 403 {
		t.Fatalf("чужой источник: %d %s", resp.StatusCode, b)
	}
}
