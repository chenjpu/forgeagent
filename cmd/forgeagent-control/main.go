package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/control"
	"github.com/chenjpu/forgeagent/internal/database"
	"github.com/chenjpu/forgeagent/internal/relay"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func main() {
	configPath := flag.String("config", "config/control.json", "path to the control plane JSON config")
	flag.Parse()
	if err := run(*configPath); err != nil {
		fmt.Fprintln(os.Stderr, "forgeagent-control:", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, err := control.LoadConfig(configPath)
	if err != nil {
		return err
	}
	logger := log.New(os.Stdout, "", log.LstdFlags|log.Lmicroseconds)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	natsOpts := []nats.Option{
		nats.Name("forgeagent-control"),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				logger.Printf("control: nats disconnected: %v", err)
			}
		}),
		nats.ReconnectHandler(func(c *nats.Conn) {
			logger.Printf("control: nats reconnected: %s", settings.RedactNATSURL(c.ConnectedUrl()))
		}),
	}
	if cfg.NATSUsernameValue() != "" {
		natsOpts = append(natsOpts, nats.UserInfo(cfg.NATSUsernameValue(), cfg.NATSPasswordValue()))
	}
	nc, err := nats.Connect(cfg.NATSURL, natsOpts...)
	if err != nil {
		return fmt.Errorf("connect NATS %s: %w", cfg.NATSURLDisplay(), err)
	}
	defer nc.Close()

	kv, err := state.OpenKV(nc, state.KVOptions{
		Prefix:      cfg.KVPrefix,
		InflightTTL: cfg.InflightTTL(),
		DLQTTL:      cfg.DLQRetention(),
	})
	if err != nil {
		return fmt.Errorf("open jetstream kv (prefix %s): %w", cfg.KVPrefix, err)
	}
	var backend control.Backend = kv
	if cfg.Database.Enabled() {
		startCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		dbStore, err := database.Open(startCtx, cfg.Database)
		cancel()
		if err != nil {
			return fmt.Errorf("open control database: %w", err)
		}
		defer func() { _ = dbStore.Close() }()
		dbBackend, err := control.NewDBBackend(kv, dbStore, logger.Printf)
		if err != nil {
			return err
		}
		if err := dbBackend.MigrateFromKV(); err != nil {
			return fmt.Errorf("migrate control data to database: %w", err)
		}
		if err := dbBackend.SyncPlatformProjection(); err != nil {
			logger.Printf("control: initial platform config projection failed: %v", err)
		}
		go dbBackend.RunPlatformProjector(ctx, time.Second)
		if n, err := dbStore.DeleteExpiredSessions(time.Now().UTC()); err != nil {
			return fmt.Errorf("cleanup expired sessions: %w", err)
		} else if n > 0 {
			logger.Printf("control: removed %d expired session(s) from database", n)
		}
		sweepDone := make(chan struct{})
		defer func() { stop(); <-sweepDone }()
		go func() {
			defer close(sweepDone)
			ticker := time.NewTicker(10 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if n, err := dbStore.DeleteExpiredSessions(time.Now().UTC()); err != nil {
						logger.Printf("control: session sweep failed: %v", err)
					} else if n > 0 {
						logger.Printf("control: removed %d expired session(s) from database", n)
					}
				}
			}
		}()
		backend = dbBackend
		logger.Printf("control: relational database enabled driver=%s (users/agents/sessions/config history/audit/usage/delivery history)", cfg.Database.Driver)
	}
	if seeded, err := control.SeedIfEmpty(backend, cfg.SeedFile); err != nil {
		return fmt.Errorf("seed platform config: %w", err)
	} else if seeded {
		logger.Printf("control: seeded platform config from %s", cfg.SeedFile)
	}
	pub, err := relay.NewNATSPublisher(nc, cfg.EventStreamConfig(), kv, cfg.PublishDeadline())
	if err != nil {
		return fmt.Errorf("init event stream publisher: %w", err)
	}
	srv, err := control.NewServer(cfg, backend, pub, logger)
	if err != nil {
		return err
	}
	if cfg.Database.Enabled() {
		historyDone := make(chan struct{})
		defer func() { stop(); <-historyDone }()
		go func() {
			defer close(historyDone)
			sync := func() {
				syncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
				if err := srv.SyncDeliveryHistory(syncCtx); err != nil && ctx.Err() == nil {
					logger.Printf("control: delivery history sync failed: %v", err)
				}
			}
			sync()
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					sync()
				}
			}
		}()
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Listen, err)
	}
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go kv.RunEventSweeper(ctx, cfg.SweepPeriod(), logger.Printf)

	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(ln) }()
	logger.Printf("control: READY listen=%s nats=%s kv_prefix=%s webhook_base=%s", ln.Addr().String(), cfg.NATSURLDisplay(), cfg.KVPrefix, cfg.WebhookBaseURL)

	select {
	case <-ctx.Done():
		logger.Printf("control: shutting down")
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shCtx)
		return nil
	case err := <-errc:
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("http server: %w", err)
	}
}
