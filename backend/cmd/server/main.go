// Команда server запускает веб-приложение Remote Docker Manager (backend).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/psg1g/dockerweb/backend/internal/api"
	"github.com/psg1g/dockerweb/backend/internal/config"
	"github.com/psg1g/dockerweb/backend/internal/hostkeys"
	"github.com/psg1g/dockerweb/backend/internal/journal"
	"github.com/psg1g/dockerweb/backend/internal/mongostore"
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
)

// main — точка входа: запускает run и при фатальной ошибке пишет её в лог и завершает программу с кодом 1.
func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// run — собирает все части сервера (настройки, хранилище ключей, журнал, пул SSH, HTTP-сервер), запускает его и аккуратно останавливает по сигналу завершения.
func run(log *slog.Logger) error {
	// Настройки читаются из переменных окружения (см. .env.example); неверное значение — сразу ошибка запуска.
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// Хранилище доверенных ключей SSH-серверов (файл known_hosts.json): так защищаемся от подмены сервера.
	store, err := hostkeys.Open(cfg.KnownHostsFile)
	if err != nil {
		return err
	}
	if cfg.InsecureHostKey {
		log.Warn("INSECURE_HOST_KEY=true: ключи SSH-серверов НЕ проверяются. Используйте только для разработки!")
	}

	// Пул SSH-соединений: держит соединения открытыми, проверяет их keep-alive, переподключает и закрывает по простою.
	pool := sshpool.New(
		sshpool.NewSSHDialer(store, cfg.DialTimeout, cfg.InsecureHostKey),
		sshpool.Config{
			MaxConns: cfg.MaxConnections, IdleTimeout: cfg.IdleTimeout,
			KeepAliveInterval: cfg.KeepAliveInterval, ReconnectTimeout: cfg.DialTimeout + 5*time.Second,
		},
		log,
	)

	// Журнал действий: MongoDB, если задан MONGO_URI, иначе в памяти.
	var jstore journal.Store = journal.NewMemoryStore(1000)
	if cfg.MongoURI != "" {
		mctx, mcancel := context.WithTimeout(context.Background(), 15*time.Second)
		ms, merr := mongostore.Open(mctx, cfg.MongoURI, cfg.MongoDB, cfg.JournalTTLDays)
		mcancel()
		if merr != nil {
			return merr // явно настроенная БД недоступна — лучше остановиться, чем молча терять историю
		}
		jstore = ms
		log.Info("journal storage: mongodb", "db", cfg.MongoDB)
	} else {
		log.Warn("MONGO_URI не задан: журнал хранится в памяти и пропадёт при перезапуске")
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		_ = jstore.Close(cctx)
	}()

	// baseCtx отменяется при остановке: это завершает долгие потоки логов (SSE),
	// иначе Shutdown ждал бы их до таймаута.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	// HTTP-слой: маршруты, CORS, сеансы и перевод ошибок. Журнал подключаем отдельно, чтобы его можно было подменить в тестах.
	apiServer := api.New(cfg, pool, log)
	apiServer.SetJournal(jstore)

	// Таймауты защищают сервер от «зависших» клиентов; WriteTimeout не задан намеренно — иначе оборвались бы долгие потоки (логи, развёртывание).
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}

	// Сервер запускается в отдельной горутине, а главная ждёт либо ошибку сервера, либо сигнал остановки (Ctrl+C / SIGTERM).
	errc := make(chan error, 1)
	go func() {
		log.Info("server started", "addr", cfg.ListenAddr, "cors", cfg.AllowedOrigins)
		errc <- srv.ListenAndServe()
	}()

	sig, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-errc:
		pool.CloseAll()
		return err
	case <-sig.Done():
	}

	// Мягкая остановка: перестаём принимать новые запросы, даём 10 секунд на завершение текущих и закрываем SSH.
	log.Info("shutting down")
	cancelBase()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("shutdown", "err", err)
	}
	pool.CloseAll() // закрывает все SSH-соединения и туннели
	return nil
}
