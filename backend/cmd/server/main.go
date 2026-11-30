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
	"github.com/psg1g/dockerweb/backend/internal/sshpool"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	store, err := hostkeys.Open(cfg.KnownHostsFile)
	if err != nil {
		return err
	}
	if cfg.InsecureHostKey {
		log.Warn("INSECURE_HOST_KEY=true: ключи SSH-серверов НЕ проверяются. Используйте только для разработки!")
	}

	pool := sshpool.New(
		sshpool.NewSSHDialer(store, cfg.DialTimeout, cfg.InsecureHostKey),
		sshpool.Config{
			MaxConns: cfg.MaxConnections, IdleTimeout: cfg.IdleTimeout,
			KeepAliveInterval: cfg.KeepAliveInterval, ReconnectTimeout: cfg.DialTimeout + 5*time.Second,
		},
		log,
	)

	// baseCtx отменяется при остановке: это завершает долгие потоки логов (SSE),
	// иначе Shutdown ждал бы их до таймаута.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.New(cfg, pool, log).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}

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
