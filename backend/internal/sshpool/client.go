// Пакет sshpool управляет SSH-соединениями: пул, keep-alive, переподключение
// и проброс портов (туннели). Работа с настоящим SSH спрятана за интерфейсом
// Client, поэтому пул можно тестировать без сети.
package sshpool

import (
	"context"
	"errors"
	"io"
	"net"
)

// ExecResult — результат выполнения команды на удалённом сервере.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Client — одно установленное SSH-соединение.
type Client interface {
	// Exec выполняет команду в новой SSH-сессии (канале) поверх того же соединения.
	Exec(ctx context.Context, cmd string) (ExecResult, error)
	// Stream выполняет команду и пишет вывод (stdout+stderr) в w до завершения или отмены ctx.
	Stream(ctx context.Context, cmd string, w io.Writer) error
	// Run выполняет команду, подавая stdin (может быть nil) и пересылая вывод (stdout+stderr)
	// в out по мере появления. Возвращает код выхода команды; error — только при сбое
	// соединения или отмене ctx. Нужна для загрузки файлов (tar через stdin) и долгих сборок.
	Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error)
	// Dial открывает TCP-соединение к addr со стороны сервера (для проброса портов).
	Dial(network, addr string) (net.Conn, error)
	// Ping проверяет, что соединение живо (keep-alive).
	Ping() error
	Close() error
}

// Ошибки пула. Проверяются через errors.Is / errors.As.
var (
	// ErrConnection означает обрыв SSH-соединения: команда не была выполнена.
	ErrConnection = errors.New("ssh connection lost")
	// ErrConnect — не удалось установить соединение (сеть, порт, таймаут).
	ErrConnect = errors.New("ssh connect failed")
	// ErrAuth — неверный логин, пароль или ключ.
	ErrAuth = errors.New("ssh authentication failed")
	// ErrPassphraseRequired — приватный ключ зашифрован, нужна парольная фраза.
	ErrPassphraseRequired = errors.New("private key requires a passphrase")
	// ErrPoolFull — достигнут лимит соединений.
	ErrPoolFull = errors.New("connection pool is full")
	// ErrNotConnected — соединение закрыто и восстановить его не удалось.
	ErrNotConnected = errors.New("not connected")
)

// HostKeyError возвращается, когда ключ сервера не подтверждён или изменился.
type HostKeyError struct {
	Kind        string // "unknown" — первый контакт; "changed" — отпечаток не совпал
	HostPort    string
	KeyType     string
	Fingerprint string // отпечаток, который предъявил сервер
	Expected    string // ожидаемый (для Kind == "changed")
}

// Error формирует сообщение: ключ сервера ещё не подтверждён либо изменился (возможна подмена сервера).
func (e *HostKeyError) Error() string {
	if e.Kind == "changed" {
		return "host key for " + e.HostPort + " has changed (expected " + e.Expected + ", got " + e.Fingerprint + ")"
	}
	return "host key for " + e.HostPort + " is not trusted yet (" + e.Fingerprint + ")"
}
