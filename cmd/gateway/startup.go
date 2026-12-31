package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/console"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/probe"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func openDatabase(ctx context.Context, cfg config.Config, sqlite bool) (*sql.DB, error) {
	initCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Database.Timeout)*time.Second)
	defer cancel()
	db, err := store.Open(initCtx, cfg.Database.URL)
	if err != nil {
		if errors.Is(err, store.ErrHistory) {
			return nil, store.ErrHistory
		}
		if errors.Is(err, store.ErrTransportConflict) {
			return nil, store.ErrTransportConflict
		}
		return nil, errors.New("cannot open or migrate database")
	}
	if !sqlite {
		db.SetMaxOpenConns(cfg.Database.Max)
	}
	return db, nil
}

func serve(ctx context.Context, c config.Config, sqlite bool) (result error) {
	levels := c.Observability.Filter
	slog.Debug("gateway initialization", "version", version, "sqlite", sqlite, "console", c.Console.Enabled)
	drainBudget := time.Duration(c.Log.Drain) * time.Second
	stage := "console"
	var lock *gatewayLock
	var db *sql.DB
	var listeners []net.Listener
	release := func() error {
		for _, ln := range listeners {
			ln.Close()
		}
		var err error
		if db != nil && db.Close() != nil {
			err = errors.New("cannot close gateway database")
		}
		if lock != nil {
			err = errors.Join(err, lock.close())
		}
		return err
	}
	defer func() {
		if stage == "" {
			return
		}
		logger(slog.LevelError).Error("gateway startup failed", "stage", stage)
		closed := make(chan error, 1)
		go func() { closed <- release() }()
		select {
		case err := <-closed:
			result = errors.Join(result, err)
		case <-time.After(drainBudget):
			result = errors.Join(result, errors.New("gateway startup cleanup timed out"))
		}
	}()
	var admin *console.Console
	var e error
	servers := []*http.Server{{Addr: c.Server.Address()}}
	if c.Console.Enabled {
		admin, e = console.Prepare(c)
		if e != nil {
			var pathErr *os.PathError
			if errors.As(e, &pathErr) {
				return fmt.Errorf("cannot read console files: %w", pathErr.Err)
			}
			return e
		}
		servers = append(servers, &http.Server{Addr: c.Console.Address()})
	}
	for i, srv := range servers {
		stage = "listen_data"
		if i == 1 {
			stage = "listen_console"
		}
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", srv.Addr)
		if err != nil {
			if errors.Is(err, syscall.EADDRINUSE) {
				return syscall.EADDRINUSE
			}
			return errors.New("cannot bind gateway listener")
		}
		listeners = append(listeners, ln)
	}
	rt := new(routing.Runtime)
	if !sqlite {
		stage = "runtime_lock"
		owned, cancel := context.WithCancel(ctx)
		defer cancel()
		initCtx, end := context.WithTimeout(owned, time.Duration(c.Database.Timeout)*time.Second)
		lock, e = lockPostgres(initCtx, c.Database.URL, func() {
			rt.StopDispatch()
			cancel()
		})
		end()
		if e != nil {
			return e
		}
		ctx = owned
	}
	stage = "database"
	db, e = openDatabase(ctx, c, sqlite)
	if e != nil {
		return e
	}
	if lock != nil && !lock.check() {
		return ctx.Err()
	}
	s := &relay.Service{Runtime: rt, TransportSocket: c.Transport.Socket, DB: db, SQLite: sqlite, ImageDir: c.Limits.ImageDir, ImageMemory: c.Limits.ImageMemory}
	stage = "identity"
	if e = s.Ledger.VerifyIdentity(ctx, db, sqlite); e != nil {
		return errors.New("cannot verify billing database identity")
	}
	stage = "policy"
	if _, e = routing.LoadPolicy(ctx, db); e != nil {
		return errors.New("invalid or missing forwarding policy")
	}
	stage = "quota_recovery"
	if e = quota.RecoverResets(ctx, db, sqlite); e != nil {
		return errors.New("cannot reconcile interrupted quota resets")
	}
	stage = "intent_recovery"
	if e = s.Ledger.Start(ctx, db, sqlite); e != nil {
		return errors.New("cannot verify billing database or recover request intents")
	}
	stage = "snapshot"
	rt.State().SetAdmissionLimits(c.Limits.MaxInFlight, c.Limits.MaxImages)
	rt.State().SetInputLimit(c.Limits.MaxInputBytes)
	if e = rt.Reload(ctx, db, sqlite); e != nil {
		if errors.Is(e, routing.ErrInputLimit) {
			return e
		}
		if admin == nil || !errors.Is(e, routing.ErrScriptLoad) || rt.Current() == nil {
			return errors.New("invalid runtime snapshot")
		}
		slog.Error("active transform script failed to load; affected capabilities unavailable until repaired in Console")
	}
	stage = "handlers"
	s.ImageSpool.MaxBytes = c.Limits.ImageSpoolMax
	s.MaxDownstreamWS = c.Limits.MaxDownstreamWS
	s.DownstreamWSIdle = time.Duration(c.Limits.DownstreamWSIdle) * time.Second
	s.UploadIdleTimeout = time.Duration(c.Limits.UploadIdleSeconds) * time.Second
	s.ImageSpool.MinFreeBytes = c.Limits.ImageSpoolMinFree
	s.CancelDrainTimeout = time.Duration(c.Forwarding.CancelDrainMS) * time.Millisecond
	s.ProxyLog = logger(levels.Proxy)
	s.MetricsLog = logger(levels.Metrics)
	s.MetricsLog.Info("billing database ready")
	if c.Diagnostics.Directory != "" {
		s.Diagnostics, e = diagnostics.New(c.Diagnostics.Directory, c.Diagnostics.Max, rt.Current().Settings.Diagnostics.Days)
		if e != nil {
			slog.Warn("diagnostics unavailable")
		}
	}
	probes := probe.New(db, sqlite, rt, c.Transport.Socket, &s.Ledger)
	probes.UploadIdleTimeout = s.UploadIdleTimeout
	s.ReportFailure = probes.Report
	s.DisableQueue = probes.QueueLoad
	lifetime, terminate := context.WithCancel(context.WithoutCancel(ctx))
	defer terminate()
	serverCtx := routing.WithProcessLifetime(lifetime)
	s.Lifetime = serverCtx
	servers[0].Handler = s.Handler()
	probes.Logs = s.Logs
	if admin != nil {
		servers[1].Handler = admin.Handler(db, sqlite, s.Reload, s)
	}
	work, stop := context.WithCancel(serverCtx)
	defer stop()
	for _, srv := range servers {
		srv.BaseContext = func(net.Listener) context.Context { return serverCtx }
		srv.ErrorLog = slog.NewLogLogger(logger(levels.HTTP).Handler(), slog.LevelError)
		srv.ReadHeaderTimeout = 10 * time.Second
		srv.IdleTimeout = 90 * time.Second
		srv.MaxHeaderBytes = 64 << 10
		srv.Protocols = new(http.Protocols)
		srv.Protocols.SetHTTP1(true)
		srv.Protocols.SetUnencryptedHTTP2(true)
	}
	if admin != nil {
		servers[1].BaseContext = func(net.Listener) context.Context { return work }
	}
	if lock != nil && ctx.Err() == nil {
		lock.check()
	}
	if err := ctx.Err(); err != nil {
		if s.Diagnostics != nil {
			s.Diagnostics.Close()
		}
		return err
	}
	stage = ""
	g := runningGateway{service: s, admin: admin, probes: probes, servers: servers, release: release, stop: stop, terminate: terminate}
	return g.run(ctx, work, c, listeners)
}
