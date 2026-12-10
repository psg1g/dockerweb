package sshpool

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClient — заглушка SSH-соединения для тестов пула.
type fakeClient struct {
	id        int32
	failExec  atomic.Bool // следующий Exec вернёт ErrConnection
	pingErr   atomic.Value
	closed    atomic.Bool
	execCalls atomic.Int32
	dialFn    func(network, addr string) (net.Conn, error)
}

func (f *fakeClient) Exec(_ context.Context, cmd string) (ExecResult, error) {
	f.execCalls.Add(1)
	if f.failExec.Load() {
		return ExecResult{}, ErrConnection
	}
	return ExecResult{Stdout: "ok:" + cmd}, nil
}
func (f *fakeClient) Stream(_ context.Context, _ string, w io.Writer) error {
	_, err := w.Write([]byte("line1\nline2\n"))
	return err
}
func (f *fakeClient) Run(_ context.Context, _ string, stdin io.Reader, out io.Writer) (int, error) {
	if stdin != nil {
		_, _ = io.Copy(io.Discard, stdin)
	}
	_, err := out.Write([]byte("ran\n"))
	return 0, err
}
func (f *fakeClient) Dial(n, a string) (net.Conn, error) {
	if f.dialFn != nil {
		return f.dialFn(n, a)
	}
	return nil, errors.New("no dial")
}
func (f *fakeClient) Ping() error {
	if v := f.pingErr.Load(); v != nil {
		return v.(error)
	}
	return nil
}
func (f *fakeClient) Close() error { f.closed.Store(true); return nil }

// fakeDialer считает вызовы и отдаёт новые fakeClient.
type fakeDialer struct {
	mu      sync.Mutex
	clients []*fakeClient
	failing atomic.Bool
}

func (d *fakeDialer) dial(_ context.Context, _ ConnectParams) (Client, error) {
	if d.failing.Load() {
		return nil, ErrConnect
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	c := &fakeClient{id: int32(len(d.clients))}
	d.clients = append(d.clients, c)
	return c, nil
}
func (d *fakeDialer) count() int { d.mu.Lock(); defer d.mu.Unlock(); return len(d.clients) }
func (d *fakeDialer) last() *fakeClient {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.clients[len(d.clients)-1]
}

func newTestPool(d *fakeDialer, cfg Config) *Pool {
	return New(d.dial, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

var params = ConnectParams{Host: "h", Port: 22, Username: "u", AuthType: "password", Password: "p"}

func TestOpenGetClose(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{MaxConns: 2})
	defer p.CloseAll()
	var closedID string
	p.OnClose = func(id string) { closedID = id }

	c, err := p.Open(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := p.Get(c.ID); !ok || got != c {
		t.Fatal("Get не нашёл соединение")
	}
	res, err := c.Exec(context.Background(), "docker ps")
	if err != nil || res.Stdout != "ok:docker ps" {
		t.Fatalf("Exec: %+v %v", res, err)
	}
	p.Close(c.ID)
	if _, ok := p.Get(c.ID); ok {
		t.Fatal("соединение должно быть удалено")
	}
	if !d.last().closed.Load() || closedID != c.ID {
		t.Fatal("клиент не закрыт или OnClose не вызван")
	}
}

func TestMaxConns(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{MaxConns: 1})
	defer p.CloseAll()
	if _, err := p.Open(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Open(context.Background(), params); !errors.Is(err, ErrPoolFull) {
		t.Fatalf("ожидали ErrPoolFull, получили %v", err)
	}
}

func TestOpenDialError(t *testing.T) {
	d := &fakeDialer{}
	d.failing.Store(true)
	p := newTestPool(d, Config{})
	defer p.CloseAll()
	if _, err := p.Open(context.Background(), params); !errors.Is(err, ErrConnect) {
		t.Fatalf("ожидали ErrConnect, получили %v", err)
	}
	if p.Len() != 0 {
		t.Fatal("неудачное соединение не должно попасть в пул")
	}
}

func TestExecReconnectsOnConnectionLoss(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)
	first := d.last()
	first.failExec.Store(true)

	res, err := c.Exec(context.Background(), "docker ps")
	if err != nil || res.Stdout != "ok:docker ps" {
		t.Fatalf("после переподключения команда должна пройти: %+v %v", res, err)
	}
	if d.count() != 2 || !first.closed.Load() {
		t.Fatalf("ожидали одно переподключение, клиентов: %d", d.count())
	}
	if st := c.Status().State; st != StateConnected {
		t.Fatalf("состояние: %s", st)
	}
}

func TestExecFailsWhenReconnectFails(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)
	d.last().failExec.Store(true)
	d.failing.Store(true)

	_, err := c.Exec(context.Background(), "docker ps")
	if !errors.Is(err, ErrNotConnected) {
		t.Fatalf("ожидали ErrNotConnected, получили %v", err)
	}
	if st := c.Status().State; st != StateDisconnected {
		t.Fatalf("состояние: %s", st)
	}
	// Сервер снова доступен — следующий вызов восстанавливает соединение.
	d.failing.Store(false)
	if _, err := c.Exec(context.Background(), "x"); err != nil {
		t.Fatalf("ленивое переподключение не сработало: %v", err)
	}
}

func TestKeepAliveReconnects(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{KeepAliveInterval: 10 * time.Millisecond})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)
	d.last().pingErr.Store(errors.New("broken pipe"))

	deadline := time.Now().Add(2 * time.Second)
	for d.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if d.count() < 2 {
		t.Fatal("keep-alive не переподключил соединение")
	}
	if c.Status().State != StateConnected {
		t.Fatal("после переподключения состояние должно быть connected")
	}
}

func TestIdleTimeout(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{IdleTimeout: 30 * time.Millisecond, JanitorInterval: 10 * time.Millisecond})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)

	deadline := time.Now().Add(2 * time.Second)
	for p.Len() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if p.Len() != 0 {
		t.Fatal("неактивное соединение должно быть закрыто")
	}
	if _, err := c.Exec(context.Background(), "x"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("после закрытия ожидали ErrNotConnected, получили %v", err)
	}
}

func TestActivityPreventsIdleClose(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{IdleTimeout: 80 * time.Millisecond, JanitorInterval: 10 * time.Millisecond})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)
	for i := 0; i < 8; i++ {
		time.Sleep(20 * time.Millisecond)
		if _, err := c.Exec(context.Background(), "x"); err != nil {
			t.Fatal(err)
		}
	}
	if p.Len() != 1 {
		t.Fatal("активное соединение закрывать нельзя")
	}
}

func TestStream(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)
	var sb safeBuf
	if err := c.Stream(context.Background(), "docker logs -f x", &sb); err != nil {
		t.Fatal(err)
	}
	if sb.String() != "line1\nline2\n" {
		t.Fatalf("вывод: %q", sb.String())
	}
}

type safeBuf struct {
	mu sync.Mutex
	b  []byte
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.b = append(s.b, p...)
	s.mu.Unlock()
	return len(p), nil
}
func (s *safeBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return string(s.b) }

// startEcho поднимает локальный TCP-сервер, возвращающий всё, что получил.
func startEcho(t *testing.T) (addr string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestTunnelForwardsTraffic(t *testing.T) {
	echoAddr, stop := startEcho(t)
	defer stop()

	d := &fakeDialer{}
	p := newTestPool(d, Config{})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)
	// «Сервер» в тесте — это локальный echo: Dial клиента просто соединяется с ним.
	d.last().dialFn = func(network, _ string) (net.Conn, error) { return net.Dial(network, echoAddr) }

	info, err := c.OpenTunnel(0, "127.0.0.1", 7)
	if err != nil {
		t.Fatal(err)
	}
	if info.LocalPort == 0 {
		t.Fatal("должен быть выбран свободный порт")
	}
	conn, err := net.Dial("tcp", info.LocalAddr)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("эхо через туннель: %q %v", buf, err)
	}
	_ = conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	var got TunnelInfo
	for time.Now().Before(deadline) {
		got = c.Tunnels()[0]
		if got.BytesIn == 5 && got.BytesOut == 5 && got.ActiveConns == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.BytesIn != 5 || got.BytesOut != 5 || got.TotalConns != 1 {
		t.Fatalf("счётчики туннеля: %+v", got)
	}

	if !c.CloseTunnel(info.ID) {
		t.Fatal("CloseTunnel вернул false")
	}
	if _, err := net.DialTimeout("tcp", info.LocalAddr, 200*time.Millisecond); err == nil {
		t.Fatal("порт должен быть закрыт после CloseTunnel")
	}
	if len(c.Tunnels()) != 0 {
		t.Fatal("список туннелей должен быть пуст")
	}
}

func TestTunnelPortInUse(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{})
	defer p.CloseAll()
	c, _ := p.Open(context.Background(), params)
	a, err := c.OpenTunnel(0, "x", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.OpenTunnel(a.LocalPort, "x", 1); !errors.Is(err, ErrPortInUse) {
		t.Fatalf("ожидали ErrPortInUse, получили %v", err)
	}
}

func TestTunnelsClosedWithConnection(t *testing.T) {
	d := &fakeDialer{}
	p := newTestPool(d, Config{})
	c, _ := p.Open(context.Background(), params)
	info, _ := c.OpenTunnel(0, "x", 1)
	p.Close(c.ID)
	if _, err := net.DialTimeout("tcp", info.LocalAddr, 200*time.Millisecond); err == nil {
		t.Fatal("туннели должны закрываться вместе с соединением")
	}
	p.CloseAll()
}
