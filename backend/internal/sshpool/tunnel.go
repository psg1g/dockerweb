// Файл tunnel.go — проброс портов (аналог `ssh -L`).
// Сервер слушает локальный порт на 127.0.0.1 и каждое входящее подключение
// пересылает через SSH на указанный адрес:порт со стороны Docker-хоста.
// Так можно открыть в браузере сервис, который на сервере доступен только локально.
package sshpool

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrPortInUse — локальный порт уже занят.
var ErrPortInUse = errors.New("local port is already in use")

// Tunnel — проброс порта (аналог ssh -L): приложение слушает локальный порт
// на 127.0.0.1 и передаёт каждое входящее соединение через SSH на
// remoteHost:remotePort (адрес разрешается на стороне сервера).
type Tunnel struct {
	ID         int
	LocalPort  int
	RemoteHost string
	RemotePort int
	CreatedAt  time.Time

	ln        net.Listener
	bytesIn   atomic.Int64 // от удалённой стороны к локальной
	bytesOut  atomic.Int64 // от локальной к удалённой
	active    atomic.Int64
	total     atomic.Int64
	mu        sync.Mutex
	lastError string
	conns     map[net.Conn]struct{}
}

// TunnelInfo — снимок туннеля для API.
type TunnelInfo struct {
	ID          int       `json:"id"`
	LocalAddr   string    `json:"localAddr"`
	LocalPort   int       `json:"localPort"`
	RemoteHost  string    `json:"remoteHost"`
	RemotePort  int       `json:"remotePort"`
	CreatedAt   time.Time `json:"createdAt"`
	BytesIn     int64     `json:"bytesIn"`
	BytesOut    int64     `json:"bytesOut"`
	ActiveConns int64     `json:"activeConns"`
	TotalConns  int64     `json:"totalConns"`
	LastError   string    `json:"lastError,omitempty"`
}

// info возвращает снимок состояния туннеля (адреса, счётчики соединений и трафика, последняя ошибка) для показа в интерфейсе.
func (t *Tunnel) info() TunnelInfo {
	t.mu.Lock()
	lastErr := t.lastError
	t.mu.Unlock()
	return TunnelInfo{
		ID: t.ID, LocalAddr: "127.0.0.1:" + strconv.Itoa(t.LocalPort), LocalPort: t.LocalPort,
		RemoteHost: t.RemoteHost, RemotePort: t.RemotePort, CreatedAt: t.CreatedAt,
		BytesIn: t.bytesIn.Load(), BytesOut: t.bytesOut.Load(),
		ActiveConns: t.active.Load(), TotalConns: t.total.Load(), LastError: lastErr,
	}
}

// setErr запоминает последнюю ошибку туннеля, чтобы показать её пользователю.
func (t *Tunnel) setErr(err error) {
	t.mu.Lock()
	t.lastError = err.Error()
	t.mu.Unlock()
}

// track регистрирует открытое соединение, чтобы закрыть его при закрытии туннеля; возвращает false, если туннель уже закрыт.
func (t *Tunnel) track(c net.Conn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conns == nil {
		return false // туннель уже закрыт
	}
	t.conns[c] = struct{}{}
	return true
}

// untrack убирает соединение из списка, когда оно завершилось само.
func (t *Tunnel) untrack(c net.Conn) {
	t.mu.Lock()
	delete(t.conns, c)
	t.mu.Unlock()
}

// close закрывает слушающий порт и все открытые через туннель соединения.
func (t *Tunnel) close() {
	_ = t.ln.Close()
	t.mu.Lock()
	conns := t.conns
	t.conns = nil
	t.mu.Unlock()
	for c := range conns {
		_ = c.Close()
	}
}

// OpenTunnel запускает проброс. localPort == 0 — выбрать свободный порт.
func (c *Conn) OpenTunnel(localPort int, remoteHost string, remotePort int) (TunnelInfo, error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return TunnelInfo{}, ErrNotConnected
	}
	// Слушаем только loopback: туннель не должен стать открытой дверью в сеть.
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)))
	if err != nil {
		if strings.Contains(err.Error(), "address already in use") {
			return TunnelInfo{}, ErrPortInUse
		}
		return TunnelInfo{}, fmt.Errorf("не удалось занять порт: %w", err)
	}
	t := &Tunnel{
		LocalPort: ln.Addr().(*net.TCPAddr).Port, RemoteHost: remoteHost, RemotePort: remotePort,
		CreatedAt: time.Now().UTC(), ln: ln, conns: map[net.Conn]struct{}{},
	}
	c.tmu.Lock()
	t.ID = c.nextTunnel
	c.nextTunnel++
	c.tunnels[t.ID] = t
	c.tmu.Unlock()

	go c.serveTunnel(t)
	return t.info(), nil
}

// CloseTunnel закрывает туннель по номеру.
func (c *Conn) CloseTunnel(id int) bool {
	c.tmu.Lock()
	t, ok := c.tunnels[id]
	delete(c.tunnels, id)
	c.tmu.Unlock()
	if ok {
		t.close()
	}
	return ok
}

// Tunnels возвращает список активных туннелей.
func (c *Conn) Tunnels() []TunnelInfo {
	c.tmu.Lock()
	out := make([]TunnelInfo, 0, len(c.tunnels))
	for _, t := range c.tunnels {
		out = append(out, t.info())
	}
	c.tmu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// closeAllTunnels закрывает все туннели соединения; вызывается при его закрытии, чтобы не оставалось «висящих» портов.
func (c *Conn) closeAllTunnels() {
	c.tmu.Lock()
	tunnels := c.tunnels
	c.tunnels = map[int]*Tunnel{}
	c.tmu.Unlock()
	for _, t := range tunnels {
		t.close()
	}
}

// serveTunnel принимает входящие подключения на локальном порту и для каждого запускает передачу данных в отдельной горутине; выходит, когда порт закрыт.
func (c *Conn) serveTunnel(t *Tunnel) {
	for {
		local, err := t.ln.Accept()
		if err != nil {
			return // слушатель закрыт
		}
		go c.pipe(t, local)
	}
}

// dialRemote открывает соединение к адресу со стороны сервера. Если ошибка
// похожа на обрыв SSH (проверка Ping не проходит), соединение восстанавливается.
func (c *Conn) dialRemote(addr string) (net.Conn, error) {
	ctx := c.ctx
	cl, err := c.current(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := cl.Dial("tcp", addr)
	if err != nil && cl.Ping() != nil {
		if rerr := c.reconnect(ctx, cl); rerr != nil {
			return nil, rerr
		}
		if cl, err = c.current(ctx); err != nil {
			return nil, err
		}
		return cl.Dial("tcp", addr)
	}
	return conn, err
}

type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

// Write записывает данные и добавляет их размер к счётчику трафика туннеля.
func (cw countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	cw.n.Add(int64(n))
	return n, err
}

type closeWriter interface{ CloseWrite() error }

// pipe соединяет локального клиента с удалённым адресом через SSH и копирует данные в обе стороны, пока одна из сторон не закроется; ошибки запоминаются в туннеле.
func (c *Conn) pipe(t *Tunnel, local net.Conn) {
	defer local.Close()
	c.touch()
	remote, err := c.dialRemote(net.JoinHostPort(t.RemoteHost, strconv.Itoa(t.RemotePort)))
	if err != nil {
		t.setErr(err)
		return
	}
	defer remote.Close()
	if !t.track(local) || !t.track(remote) {
		return
	}
	defer t.untrack(local)
	defer t.untrack(remote)

	t.active.Add(1)
	t.total.Add(1)
	defer t.active.Add(-1)

	// Два направления копируются параллельно; когда одно заканчивается,
	// второй стороне сообщаем об этом (half-close) и ждём остаток данных.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(countingWriter{remote, &t.bytesOut}, local)
		if cw, ok := remote.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(countingWriter{local, &t.bytesIn}, remote)
		if cw, ok := local.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
}
