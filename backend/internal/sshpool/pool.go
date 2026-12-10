// Файл pool.go — пул постоянных SSH-соединений.
//
// Зачем нужен: подключаться по SSH на каждый клик медленно (рукопожатие,
// авторизация). Поэтому соединение открывается один раз и живёт, пока
// пользователь работает. Пул:
//   - хранит соединения по идентификатору сеанса и ограничивает их число;
//   - шлёт keep-alive, чтобы сеть/NAT не обрывали «молчащее» соединение;
//   - при обрыве переподключается сам (учётные данные хранятся только в памяти);
//   - закрывает соединения, которые давно не использовались;
//   - при остановке сервера закрывает всё аккуратно (CloseAll).
package sshpool

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

// State — состояние соединения.
type State string

const (
	StateConnected    State = "connected"
	StateReconnecting State = "reconnecting"
	StateDisconnected State = "disconnected"
)

// Config — настройки пула.
type Config struct {
	MaxConns          int
	IdleTimeout       time.Duration // неактивные соединения закрываются
	KeepAliveInterval time.Duration // период проверки живости соединения
	ReconnectTimeout  time.Duration // лимит одной попытки переподключения
	JanitorInterval   time.Duration // как часто искать неактивные (по умолчанию 1 мин)
}

// Pool — набор открытых SSH-соединений. Каждый пользователь после входа
// получает одно соединение, которое остаётся открытым между HTTP-запросами:
// по нему выполняются все команды (каждая — в своём канале) и работают туннели.
type Pool struct {
	dial Dialer
	cfg  Config
	log  *slog.Logger

	// OnClose вызывается после закрытия соединения (нужно, чтобы освободить
	// связанные с ним данные, например журнал). Задавать до использования пула.
	OnClose func(id string)

	mu    sync.RWMutex
	conns map[string]*Conn

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// New создаёт пул и запускает фоновую уборку неактивных соединений.
func New(dial Dialer, cfg Config, log *slog.Logger) *Pool {
	if log == nil {
		log = slog.Default()
	}
	if cfg.JanitorInterval <= 0 {
		cfg.JanitorInterval = time.Minute
	}
	if cfg.ReconnectTimeout <= 0 {
		cfg.ReconnectTimeout = 15 * time.Second
	}
	if cfg.MaxConns <= 0 {
		cfg.MaxConns = 20
	}
	p := &Pool{dial: dial, cfg: cfg, log: log, conns: map[string]*Conn{}, stop: make(chan struct{})}
	p.wg.Add(1)
	go p.janitor()
	return p
}

// Open устанавливает новое соединение и помещает его в пул.
func (p *Pool) Open(ctx context.Context, params ConnectParams) (*Conn, error) {
	p.mu.RLock()
	full := len(p.conns) >= p.cfg.MaxConns
	p.mu.RUnlock()
	if full {
		return nil, ErrPoolFull
	}
	cl, err := p.dial(ctx, params)
	if err != nil {
		return nil, err
	}
	id, err := newID()
	if err != nil {
		_ = cl.Close()
		return nil, err
	}
	c := newConn(id, params, cl, p)

	p.mu.Lock()
	if len(p.conns) >= p.cfg.MaxConns { // могли занять место, пока шло подключение
		p.mu.Unlock()
		_ = cl.Close()
		return nil, ErrPoolFull
	}
	p.conns[id] = c
	p.mu.Unlock()

	p.wg.Add(1)
	go func() { defer p.wg.Done(); c.keepAliveLoop(p.cfg.KeepAliveInterval) }()
	p.log.Info("ssh connected", "id", shortID(id), "host", params.Host, "user", params.Username)
	return c, nil
}

// Get возвращает соединение по идентификатору сеанса.
func (p *Pool) Get(id string) (*Conn, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	c, ok := p.conns[id]
	return c, ok
}

// Len возвращает число открытых соединений.
func (p *Pool) Len() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.conns)
}

// Close закрывает одно соединение вместе с его туннелями.
func (p *Pool) Close(id string) {
	p.mu.Lock()
	c, ok := p.conns[id]
	delete(p.conns, id)
	p.mu.Unlock()
	if !ok {
		return
	}
	c.shutdown()
	p.log.Info("ssh closed", "id", shortID(id))
	if p.OnClose != nil {
		p.OnClose(id)
	}
}

// CloseAll останавливает пул: закрывает все соединения (graceful shutdown).
func (p *Pool) CloseAll() {
	p.stopOnce.Do(func() { close(p.stop) })
	p.mu.RLock()
	ids := make([]string, 0, len(p.conns))
	for id := range p.conns {
		ids = append(ids, id)
	}
	p.mu.RUnlock()
	for _, id := range ids {
		p.Close(id)
	}
	p.wg.Wait()
}

// janitor периодически закрывает соединения, которыми давно не пользовались.
func (p *Pool) janitor() {
	defer p.wg.Done()
	t := time.NewTicker(p.cfg.JanitorInterval)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.mu.RLock()
			var idle []string
			for id, c := range p.conns {
				if time.Since(c.LastActivity()) > p.cfg.IdleTimeout {
					idle = append(idle, id)
				}
			}
			p.mu.RUnlock()
			for _, id := range idle {
				p.log.Info("ssh idle timeout", "id", shortID(id))
				p.Close(id)
			}
		}
	}
}

// Conn — одно соединение из пула вместе с его туннелями.
type Conn struct {
	ID          string
	Host        string
	Port        int
	Username    string
	ConnectedAt time.Time

	pool   *Pool
	params ConnectParams
	ctx    context.Context
	cancel context.CancelFunc

	reconnMu sync.Mutex // сериализует переподключения

	mu           sync.Mutex // защищает поля ниже
	client       Client
	state        State
	lastActivity time.Time
	lastError    string
	closed       bool

	tmu        sync.Mutex // защищает туннели
	tunnels    map[int]*Tunnel
	nextTunnel int
}

// newConn — создаёт обёртку над SSH-клиентом и запускает keep-alive.
func newConn(id string, p ConnectParams, cl Client, pool *Pool) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	return &Conn{
		ID: id, Host: p.Host, Port: p.Port, Username: p.Username, ConnectedAt: now,
		pool: pool, params: p, ctx: ctx, cancel: cancel,
		client: cl, state: StateConnected, lastActivity: now,
		tunnels: map[int]*Tunnel{}, nextTunnel: 1,
	}
}

// Status — снимок состояния для API.
type Status struct {
	State        State
	LastError    string
	LastActivity time.Time
}

// Status возвращает текущее состояние соединения.
func (c *Conn) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{State: c.state, LastError: c.lastError, LastActivity: c.lastActivity}
}

// LastActivity — время последнего действия пользователя.
func (c *Conn) LastActivity() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastActivity
}

// touch — запоминает время последней активности (нужно для закрытия по простою).
func (c *Conn) touch() {
	c.mu.Lock()
	c.lastActivity = time.Now()
	c.mu.Unlock()
}

// current возвращает рабочий клиент; при необходимости восстанавливает соединение.
func (c *Conn) current(ctx context.Context) (Client, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	if c.state == StateConnected {
		cl := c.client
		c.mu.Unlock()
		return cl, nil
	}
	c.mu.Unlock()
	if err := c.reconnect(ctx, nil); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrNotConnected
	}
	return c.client, nil
}

// reconnect заново устанавливает соединение. failed — клиент, на котором
// произошла ошибка: если за время ожидания блокировки кто-то уже заменил его,
// второе переподключение не нужно.
func (c *Conn) reconnect(ctx context.Context, failed Client) error {
	c.reconnMu.Lock()
	defer c.reconnMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrNotConnected
	}
	if (failed != nil && c.client != failed) || (failed == nil && c.state == StateConnected) {
		c.mu.Unlock()
		return nil // уже восстановлено
	}
	c.state = StateReconnecting
	old := c.client
	c.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}
	rctx, cancel := context.WithTimeout(ctx, c.pool.cfg.ReconnectTimeout)
	defer cancel()
	nc, err := c.pool.dial(rctx, c.params)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.state = StateDisconnected
		c.lastError = err.Error()
		c.pool.log.Warn("ssh reconnect failed", "id", shortID(c.ID), "err", err)
		return fmt.Errorf("%w: %w", ErrNotConnected, err)
	}
	if c.closed {
		_ = nc.Close()
		return ErrNotConnected
	}
	c.client, c.state, c.lastError = nc, StateConnected, ""
	c.pool.log.Info("ssh reconnected", "id", shortID(c.ID))
	return nil
}

// Exec выполняет команду. Если соединение оборвалось до запуска команды,
// пул один раз переподключается и повторяет попытку.
func (c *Conn) Exec(ctx context.Context, cmd string) (ExecResult, error) {
	c.touch()
	cl, err := c.current(ctx)
	if err != nil {
		return ExecResult{}, err
	}
	res, err := cl.Exec(ctx, cmd)
	if errors.Is(err, ErrConnection) {
		if rerr := c.reconnect(ctx, cl); rerr != nil {
			return res, rerr
		}
		if cl, err = c.current(ctx); err != nil {
			return ExecResult{}, err
		}
		res, err = cl.Exec(ctx, cmd)
	}
	return res, err
}

// Stream выполняет долгую команду (например, docker logs -f) и пишет вывод в w.
func (c *Conn) Stream(ctx context.Context, cmd string, w io.Writer) error {
	c.touch()
	cl, err := c.current(ctx)
	if err != nil {
		return err
	}
	err = cl.Stream(ctx, cmd, w)
	if errors.Is(err, ErrConnection) {
		// Вывод мог быть частично отправлен, поэтому повтор не делаем:
		// просто восстанавливаем соединение для следующих запросов.
		if rerr := c.reconnect(ctx, cl); rerr != nil {
			return rerr
		}
	}
	return err
}

// Run выполняет команду со stdin и потоковым выводом (загрузка файлов, сборка образов).
// Повторять после обрыва нельзя — stdin уже частично прочитан, поэтому при сбое
// соединения оно лишь восстанавливается для следующих запросов, а ошибка возвращается.
func (c *Conn) Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	c.touch()
	cl, err := c.current(ctx)
	if err != nil {
		return 0, err
	}
	code, err := cl.Run(ctx, cmd, stdin, out)
	if errors.Is(err, ErrConnection) {
		if rerr := c.reconnect(ctx, cl); rerr != nil {
			return code, rerr
		}
	}
	return code, err
}

// keepAliveLoop периодически проверяет соединение и чинит его при обрыве.
func (c *Conn) keepAliveLoop(interval time.Duration) {
	if interval <= 0 {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C:
			c.mu.Lock()
			cl, st := c.client, c.state
			c.mu.Unlock()
			switch st {
			case StateConnected:
				if err := cl.Ping(); err != nil {
					c.pool.log.Warn("ssh keepalive failed", "id", shortID(c.ID), "err", err)
					_ = c.reconnect(c.ctx, cl)
				}
			case StateDisconnected:
				_ = c.reconnect(c.ctx, nil)
			}
		}
	}
}

// shutdown закрывает туннели и SSH-соединение. Вызывать через Pool.Close.
func (c *Conn) shutdown() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	cl := c.client
	c.mu.Unlock()
	c.cancel()
	c.closeAllTunnels()
	if cl != nil {
		_ = cl.Close()
	}
}

// newID — генерирует случайный идентификатор сеанса (его получает браузер в cookie).
func newID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// shortID — укороченный идентификатор для логов (полный — секрет сеанса).
func shortID(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

// Touch отмечает активность пользователя (например, во время долгого потока
// логов), чтобы соединение не закрылось по таймауту бездействия.
func (c *Conn) Touch() { c.touch() }
