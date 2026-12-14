// Файл dial.go — настоящее SSH-подключение (через golang.org/x/crypto/ssh):
// проверка ключа сервера, вход по паролю или ключу, выполнение команд,
// потоковый вывод, keep-alive. Всё остальное приложение видит это только
// через интерфейс Client, поэтому в тестах его заменяют заглушкой.
package sshpool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/psg1g/dockerweb/backend/internal/hostkeys"
)

// ConnectParams — параметры подключения. Пароль и ключ живут только в памяти
// на время сеанса (нужны для автоматического переподключения) и не пишутся ни
// на диск, ни в логи.
type ConnectParams struct {
	Host             string
	Port             int
	Username         string
	AuthType         string // "password" | "key"
	Password         string
	PrivateKey       string
	Passphrase       string
	TrustFingerprint string // отпечаток, который пользователь подтвердил в интерфейсе
}

// Addr возвращает "host:port" (корректно и для IPv6).
func (p ConnectParams) Addr() string {
	return net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
}

// Dialer устанавливает новое соединение. В тестах подменяется заглушкой.
type Dialer func(ctx context.Context, p ConnectParams) (Client, error)

// HostKeyStore — то, что нужно dialer'у от хранилища отпечатков.
type HostKeyStore interface {
	Get(hostPort string) (hostkeys.Entry, bool)
	Add(hostPort string, e hostkeys.Entry) error
}

// NewSSHDialer создаёт Dialer на основе golang.org/x/crypto/ssh.
// insecure=true отключает проверку ключа сервера — только для разработки.
func NewSSHDialer(store HostKeyStore, timeout time.Duration, insecure bool) Dialer {
	return func(ctx context.Context, p ConnectParams) (Client, error) {
		auth, err := authMethods(p)
		if err != nil {
			return nil, err
		}

		// Ошибку проверки ключа запоминаем сами: ssh.NewClientConn оборачивает её
		// в общее «handshake failed», и по тексту её не отличить.
		var hkErr *HostKeyError
		hostKeyCallback := func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if insecure {
				return nil
			}
			hp, fp := p.Addr(), ssh.FingerprintSHA256(key)
			if known, ok := store.Get(hp); ok {
				if known.Fingerprint == fp {
					return nil
				}
				hkErr = &HostKeyError{Kind: "changed", HostPort: hp, KeyType: key.Type(), Fingerprint: fp, Expected: known.Fingerprint}
				return hkErr
			}
			if p.TrustFingerprint != "" && p.TrustFingerprint == fp {
				return store.Add(hp, hostkeys.Entry{KeyType: key.Type(), Fingerprint: fp})
			}
			hkErr = &HostKeyError{Kind: "unknown", HostPort: hp, KeyType: key.Type(), Fingerprint: fp}
			return hkErr
		}

		cfg := &ssh.ClientConfig{
			User:            p.Username,
			Auth:            auth,
			HostKeyCallback: hostKeyCallback,
			Timeout:         timeout,
		}

		d := net.Dialer{Timeout: timeout}
		conn, err := d.DialContext(ctx, "tcp", p.Addr())
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrConnect, err)
		}
		// Рукопожатие SSH тоже не должно висеть бесконечно.
		_ = conn.SetDeadline(time.Now().Add(timeout))
		sc, chans, reqs, err := ssh.NewClientConn(conn, p.Addr(), cfg)
		if err != nil {
			_ = conn.Close()
			if hkErr != nil {
				return nil, hkErr
			}
			if strings.Contains(err.Error(), "unable to authenticate") {
				return nil, fmt.Errorf("%w: %v", ErrAuth, err)
			}
			return nil, fmt.Errorf("%w: %v", ErrConnect, err)
		}
		_ = conn.SetDeadline(time.Time{})
		return &sshClient{c: ssh.NewClient(sc, chans, reqs)}, nil
	}
}

// authMethods — собирает способы входа: пароль, keyboard-interactive или приватный ключ (с парольной фразой).
func authMethods(p ConnectParams) ([]ssh.AuthMethod, error) {
	switch p.AuthType {
	case "password":
		return []ssh.AuthMethod{
			ssh.Password(p.Password),
			// Многие серверы принимают пароль только через keyboard-interactive.
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = p.Password
				}
				return answers, nil
			}),
		}, nil
	case "key":
		var (
			signer ssh.Signer
			err    error
		)
		if p.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(p.PrivateKey), []byte(p.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(p.PrivateKey))
		}
		if err != nil {
			var missing *ssh.PassphraseMissingError
			if errors.As(err, &missing) {
				return nil, ErrPassphraseRequired
			}
			return nil, fmt.Errorf("%w: не удалось прочитать приватный ключ: %v", ErrAuth, err)
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	return nil, fmt.Errorf("%w: неизвестный способ аутентификации %q", ErrAuth, p.AuthType)
}

// sshClient — реализация Client поверх *ssh.Client.
type sshClient struct{ c *ssh.Client }

const maxOutput = 8 << 20 // 8 МБ вывода команды — защитный предел

// limitedBuffer не даёт команде забить память бесконечным выводом.
type limitedBuffer struct{ bytes.Buffer }

// Write записывает вывод команды в буфер, но не больше maxOutput байт: лишнее отбрасывается, чтобы огромный вывод не съел память.
func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxOutput {
		return len(p), nil // молча отбрасываем лишнее
	}
	return b.Buffer.Write(p)
}

// Exec — выполняет команду в новой SSH-сессии (на одном соединении их может быть много) и возвращает вывод и код выхода.
func (s *sshClient) Exec(ctx context.Context, cmd string) (ExecResult, error) {
	sess, err := s.c.NewSession()
	if err != nil {
		return ExecResult{}, fmt.Errorf("%w: %v", ErrConnection, err)
	}
	defer sess.Close()
	var stdout, stderr limitedBuffer
	sess.Stdout, sess.Stderr = &stdout, &stderr

	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Close() // прерываем канал, команда на сервере получит SIGHUP
		return ExecResult{}, ctx.Err()
	case err := <-done:
		res := ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}
		var exit *ssh.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exit):
			res.ExitCode = exit.ExitStatus()
		default:
			return res, fmt.Errorf("%w: %v", ErrConnection, err)
		}
		return res, nil
	}
}

// Stream — выполняет долгую команду и пишет её вывод по мере появления (для живых логов).
func (s *sshClient) Stream(ctx context.Context, cmd string, w io.Writer) error {
	sess, err := s.c.NewSession()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrConnection, err)
	}
	defer sess.Close()
	sess.Stdout, sess.Stderr = w, w

	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return ctx.Err()
	case err := <-done:
		var exit *ssh.ExitError
		if err == nil || errors.As(err, &exit) {
			return nil
		}
		return fmt.Errorf("%w: %v", ErrConnection, err)
	}
}

// syncWriter сериализует записи: библиотека SSH может писать stdout и stderr из разных горутин.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// Write записывает данные под мьютексом: в один приёмник пишут stdout и stderr одновременно, и без блокировки данные могли бы перемешаться или вызвать гонку.
func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// Run — выполняет команду со stdin и потоковым выводом, возвращает код выхода.
func (s *sshClient) Run(ctx context.Context, cmd string, stdin io.Reader, out io.Writer) (int, error) {
	sess, err := s.c.NewSession()
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrConnection, err)
	}
	defer sess.Close()
	if stdin != nil {
		sess.Stdin = stdin
	}
	if out != nil {
		w := &syncWriter{w: out}
		sess.Stdout, sess.Stderr = w, w
	}

	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Close()
		return 0, ctx.Err()
	case err := <-done:
		var exit *ssh.ExitError
		switch {
		case err == nil:
			return 0, nil
		case errors.As(err, &exit):
			return exit.ExitStatus(), nil
		default:
			return 0, fmt.Errorf("%w: %v", ErrConnection, err)
		}
	}
}

// Dial — открывает TCP-подключение изнутри SSH (основа проброса портов).
func (s *sshClient) Dial(network, addr string) (net.Conn, error) { return s.c.Dial(network, addr) }

// Ping отправляет keep-alive запрос OpenSSH. Сервер может ответить «не знаю
// такого запроса» — это нормально; ошибка бывает только при обрыве соединения.
func (s *sshClient) Ping() error {
	_, _, err := s.c.SendRequest("keepalive@openssh.com", true, nil)
	return err
}

// Close — закрывает SSH-соединение.
func (s *sshClient) Close() error { return s.c.Close() }
