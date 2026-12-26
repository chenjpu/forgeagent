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

	"github.com/chenjpu/forgeagent/internal/relay"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func main() {
	configPath := flag.String("config", "config/relay.json", "path to the relay JSON config")
	flag.Parse()
	if err := run(*configPath); err != nil {
		fmt.Fprintln(os.Stderr, "forgeagent-relay:", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, err := relay.LoadConfig(configPath)
	if err != nil {
		return err
	}
	logger := log.New(os.Stdout, "", log.LstdFlags|log.Lmicroseconds)

	natsOpts := []nats.Option{
		nats.Name("forgeagent-relay"),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				logger.Printf("relay: nats disconnected: %v", err)
			}
		}),
		nats.ReconnectHandler(func(c *nats.Conn) {
			logger.Printf("relay: nats reconnected: %s", settings.RedactNATSURL(c.ConnectedUrl()))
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
	pub, err := relay.NewNATSPublisher(nc, cfg.EventStreamConfig(), kv, cfg.PublishDeadline())
	if err != nil {
		return fmt.Errorf("init event stream publisher: %w", err)
	}
	srv, err := relay.NewServerWithCoord(cfg, pub, kv, logger)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go kv.RunEventSweeper(ctx, cfg.SweepPeriod(), logger.Printf)
	if err := kv.WatchPlatformConfig(ctx, func(doc settings.Document) {
		if err := srv.ApplyProjects(doc.Projects); err != nil {
			logger.Printf("relay: apply platform config rev=%d failed: %v", doc.Revision, err)
			return
		}
		logger.Printf("relay: applied platform config rev=%d projects=%d", doc.Revision, len(doc.Projects))
	}); err != nil {
		logger.Printf("relay: watch platform config failed: %v", err)
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Listen, err)
	}
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(ln) }()
	logger.Printf("relay: READY listen=%s nats=%s projects=%d", ln.Addr().String(), cfg.NATSURLDisplay(), srv.ProjectCount())

	select {
	case <-ctx.Done():
		logger.Printf("relay: shutting down")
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
