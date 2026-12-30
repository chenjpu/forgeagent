package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
	"github.com/chenjpu/forgeagent/internal/worker"
)

func main() {
	configPath := flag.String("config", "config/worker.json", "path to the worker JSON config")
	offline := flag.Bool("offline", false, "mark this worker offline on relay and exit")
	flag.Parse()
	var err error
	if *offline {
		err = runOffline(*configPath)
	} else {
		err = run(*configPath)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "forgeagent-worker:", err)
		os.Exit(1)
	}
}

// runOffline performs a best-effort immediate offline notification without
// starting NATS/KV or processing tasks. It is used by `task stop` on platforms
// that force-kill the worker process.
func runOffline(configPath string) error {
	cfg, err := worker.LoadConfig(configPath)
	if err != nil {
		return err
	}
	logger := log.New(os.Stdout, "", log.LstdFlags|log.Lmicroseconds)
	if cfg.IsRegistrationMode() && strings.TrimSpace(cfg.RelayURL) == "" {
		bootCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		info, err := worker.Bootstrap(bootCtx, cfg.ControlURL, cfg.WorkerID, cfg.WorkerTokenValue(), nil)
		cancel()
		if err != nil {
			return fmt.Errorf("worker bootstrap for offline notify: %w", err)
		}
		if err := cfg.ApplyBootstrap(info); err != nil {
			return fmt.Errorf("apply bootstrap settings for offline notify: %w", err)
		}
	}
	return worker.NotifyOffline(cfg, logger.Printf)
}

func run(configPath string) error {
	cfg, err := worker.LoadConfig(configPath)
	if err != nil {
		return err
	}
	logger := log.New(os.Stdout, "", log.LstdFlags|log.Lmicroseconds)
	identitySource := "worker.json"
	if cfg.WorkerIDFile != "" {
		identitySource = cfg.WorkerIDFile
	}
	logger.Printf("worker: config=%s worker_id=%s identity_source=%s", configPath, cfg.WorkerID, identitySource)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var (
		store       state.Store
		kv          *state.KVStore
		nc          *nats.Conn
		guardRemote bool
	)
	if cfg.IsRegistrationMode() {
		bootCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		info, err := worker.Bootstrap(bootCtx, cfg.ControlURL, cfg.WorkerID, cfg.WorkerTokenValue(), nil)
		cancel()
		if err != nil {
			return fmt.Errorf("worker bootstrap: %w", err)
		}
		observeOnly := info.VersionStatus == version.StatusUnsupported
		if (info.VersionStatus == version.StatusOutdated || observeOnly) && strings.TrimSpace(info.VersionWarning) != "" {
			logger.Printf("worker: NOTICE %s", info.VersionWarning)
		}
		if err := cfg.ApplyBootstrap(info); err != nil {
			return fmt.Errorf("apply bootstrap settings: %w", err)
		}
		if observeOnly {
			logger.Printf("worker: entering observe-only mode: version incompatible; heartbeat only, no NATS connection, subscriptions, project leases or task processing")
			runErr := worker.RunObserveOnly(ctx, cfg, logger.Printf)
			_ = worker.NotifyOffline(cfg, logger.Printf)
			return runErr
		}
		guardRemote = info.GuardrailsBackend == worker.GuardrailsBackendDatabase
		logger.Printf("worker: bootstrap control=%s nats_url=%s kv_prefix=%s relay_url=%s guardrails_backend=%s",
			cfg.ControlURL, cfg.NATSURLDisplay(), cfg.KVPrefix, cfg.RelayURL, info.GuardrailsBackend)
	} else if warning := cfg.LegacyCompatWarning(); warning != "" {
		logger.Printf("worker: WARNING %s", warning)
	}

	if cfg.StateStoreKind() == "file" {
		fs, err := state.Load(cfg.StateFile)
		if err != nil {
			return err
		}
		store = state.NewFileStore(fs)
	} else {
		natsOpts := []nats.Option{
			nats.Name("forgeagent-worker-" + cfg.WorkerID),
			nats.MaxReconnects(-1),
			nats.ReconnectWait(time.Second),
			nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
				if err != nil {
					logger.Printf("worker: nats disconnected: %v", err)
				}
			}),
			nats.ReconnectHandler(func(c *nats.Conn) {
				logger.Printf("worker: nats reconnected: %s", settings.RedactNATSURL(c.ConnectedUrl()))
			}),
		}
		if cfg.NATSUsernameValue() != "" {
			natsOpts = append(natsOpts, nats.UserInfo(cfg.NATSUsernameValue(), cfg.NATSPasswordValue()))
		}
		nc, err = nats.Connect(cfg.NATSURL, natsOpts...)
		if err != nil {
			return fmt.Errorf("connect NATS %s: %w", cfg.NATSURLDisplay(), err)
		}
		defer nc.Close()
		kv, err = state.OpenKV(nc, state.KVOptions{
			Prefix:      cfg.KVPrefix,
			InflightTTL: cfg.InflightTTL(),
			DLQTTL:      cfg.DLQRetention(),
		})
		if err != nil {
			return fmt.Errorf("open jetstream kv (prefix %s): %w", cfg.KVPrefix, err)
		}
		store = kv
	}

	oc := opencode.NewClient(cfg.OpenCode.URL, cfg.OpenCode.Password, cfg.OpenCode.Agent)
	sup, err := worker.NewSupervisor(cfg, store, oc, logger.Printf)
	if err != nil {
		return err
	}
	if guardRemote {
		guardStore, err := worker.NewControlProjectGuard(cfg)
		if err != nil {
			return fmt.Errorf("init control project guard: %w", err)
		}
		sup.SetProjectGuardStore(guardStore)
		logger.Printf("worker: shared project guardrails backed by control database")
	}
	if nc != nil {
		sup.SetNATSConn(nc)
	}
	if kv != nil {
		lease, err := worker.AcquireInstanceLease(kv, cfg.WorkerID)
		if err != nil {
			return fmt.Errorf("worker single-instance lock: %w", err)
		}
		defer lease.Release()
		logger.Printf("worker: single-instance lease acquired worker_id=%s", cfg.WorkerID)
		go kv.RunEventSweeper(ctx, cfg.SweepPeriod(), logger.Printf)
		if err := kv.WatchPlatformConfig(ctx, func(doc settings.Document) {
			logger.Printf("worker: platform config revision=%d projects=%d", doc.Revision, len(doc.Projects))
			if err := sup.ApplyPlatform(doc); err != nil {
				logger.Printf("worker: apply platform config revision=%d failed: %v", doc.Revision, err)
			}
		}); err != nil {
			logger.Printf("worker: watch platform config failed: %v", err)
		}
		for {
			sessionCtx, cancelSession := context.WithCancel(ctx)
			var leaseLost atomic.Bool
			renewDone := make(chan struct{})
			sup.SetProjectLeaseStore(kv, lease.InstanceID())
			go func() {
				defer close(renewDone)
				lease.RunRenew(sessionCtx, func() {
					leaseLost.Store(true)
					cancelSession()
				}, logger.Printf)
			}()
			runErr := sup.Run(sessionCtx)
			authFailed := sup.HeartbeatAuthFailed()
			cancelSession()
			<-renewDone
			if runErr == nil && !authFailed && leaseLost.Load() && ctx.Err() == nil {
				logger.Printf("worker: single-instance lease lost; pausing event consumption and waiting to reacquire")
				if err := lease.WaitAcquire(ctx, logger.Printf); err != nil {
					return nil
				}
				continue
			}
			// Avoid clobbering a new owner's heartbeat when this process lost
			// the lease; credentials failure or signal shutdown may notify.
			if authFailed || !leaseLost.Load() {
				_ = worker.NotifyOffline(cfg, logger.Printf)
			}
			return runErr
		}
	}
	runErr := sup.Run(ctx)
	_ = worker.NotifyOffline(cfg, logger.Printf)
	return runErr
}
