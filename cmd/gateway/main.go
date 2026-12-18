package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/console"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/journal"
	"github.com/oai404iao/ai_gateway/internal/oauth"
	"github.com/oai404iao/ai_gateway/internal/probe"
	"github.com/oai404iao/ai_gateway/internal/rankings"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/store"
)

const version = "0.15.3"

func main() {
	syscall.Umask(0077)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "gateway command failed:", err)
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string, in io.Reader) error {
	f := flag.NewFlagSet("gateway", flag.ContinueOnError)
	path := f.String("config", "./config/config.toml", "configuration")
	email := f.String("email", "", "admin email")
	name := f.String("display-name", "", "admin name")
	stdin := f.Bool("password-stdin", false, "read password from stdin")
	source := f.String("source", "", "snapshot")
	dest := f.String("destination", "", "new directory")
	cmd := "serve"
	if len(args) > 0 {
		switch args[0] {
		case "verify-sqlite-restore":
			if len(args) != 3 {
				return errors.New("usage: verify-sqlite-restore <database path> <database UUID>")
			}
			return store.VerifySQLiteRestore(ctx, args[1], args[2])
		case "--version", "version", "-V":
			if len(args) != 1 {
				return errors.New("unexpected version arguments")
			}
			fmt.Println("ai-gateway " + version)
			return nil
		case "bootstrap-admin", "reset-admin-password", "backup-sqlite", "restore-sqlite", "serve":
			cmd = args[0]
			args = args[1:]
		default:
			if len(args) == 1 && !strings.HasPrefix(args[0], "-") {
				*path = args[0]
				args = nil
			}
		}
	}
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		return errors.New("invalid arguments")
	}
	if cmd == "restore-sqlite" {
		if *source == "" || *dest == "" {
			return errors.New("source and destination required")
		}
		abs, e := filepath.Abs(*dest)
		if e != nil {
			return e
		}
		if e = os.Mkdir(abs, 0700); e != nil {
			return e
		}
		return store.RestoreSQLite(ctx, *source, "sqlite://"+filepath.Join(abs, "database/gateway.sqlite"), filepath.Join(abs, "spool"))
	}
	cfg, e := config.Load(*path)
	if e != nil {
		return e
	}
	slog.SetDefault(logger(cfg.Observability.Filter.Gateway))
	sqlite := strings.HasPrefix(cfg.Database.URL, "sqlite:")
	if cmd == "backup-sqlite" {
		if *dest == "" || !sqlite {
			return errors.New("SQLite and destination required")
		}
		return store.BackupSQLite(ctx, cfg.Database.URL, cfg.Log.Dir, *dest)
	}
	initCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Database.Timeout)*time.Second)
	db, e := store.Open(initCtx, cfg.Database.URL)
	cancel()
	if e != nil {
		return errors.New("cannot open or migrate database")
	}
	defer db.Close()
	if !sqlite {
		db.SetMaxOpenConns(cfg.Database.Max)
	}
	if cmd != "serve" {
		if !*stdin {
			return errors.New("password-stdin required")
		}
		b, e := io.ReadAll(io.LimitReader(in, 1027))
		if e != nil || len(b) > 1026 {
			return errors.New("invalid password input")
		}
		defer clear(b)
		password := strings.TrimRight(string(b), "\r\n")
		if cmd == "bootstrap-admin" {
			e = auth.BootstrapAdmin(ctx, db, sqlite, *email, *name, password)
		} else {
			e = auth.ResetAdminPassword(ctx, db, sqlite, *email, password)
		}
		if e != nil {
			return errors.New("admin operation failed")
		}
		return nil
	}
	return serve(ctx, cfg, db, sqlite)
}
func logger(level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

func serve(ctx context.Context, c config.Config, db *sql.DB, sqlite bool) error {
	levels := c.Observability.Filter
	slog.Debug("gateway initialization", "version", version, "sqlite", sqlite, "console", c.Console.Enabled, "connector", c.Plugin.Path != "")
	if err := oauth.CheckLegacyOperations(ctx, db, sqlite); err != nil {
		return err
	}
	j, e := journal.OpenWithLimits(c.Log.Dir, c.Log.Max, c.Log.Free)
	if e != nil {
		return e
	}
	defer j.Close()
	identity := "SELECT database_id FROM public._gateway_journal_identity"
	if sqlite {
		identity = "SELECT database_id FROM _gateway_sqlite_identity"
	}
	var databaseID string
	if e = db.QueryRowContext(ctx, identity).Scan(&databaseID); e != nil {
		return e
	}
	if e = j.BindDatabase(databaseID); e != nil {
		return e
	}
	for _, id := range j.Unresolved() {
		slog.Error("request_log_reconciliation_required", "id", id)
	}
	if e = settings.Ensure(ctx, db); e != nil {
		return errors.New("cannot initialize forwarding policy")
	}
	rt := new(routing.Runtime)
	if e = rt.Reload(ctx, db, sqlite); e != nil {
		return errors.New("invalid runtime snapshot")
	}
	s := &relay.Service{Runtime: rt, DB: db, SQLite: sqlite, Journal: j, ImageDir: c.Limits.ImageDir, ImageMemory: c.Limits.ImageMemory}
	s.ProxyLog = logger(levels.Proxy)
	s.MetricsLog = logger(levels.Metrics)
	if c.Diagnostics.Directory != "" {
		s.Diagnostics, e = diagnostics.New(c.Diagnostics.Directory, c.Diagnostics.Max, rt.Current().Settings.Diagnostics.Days)
		if e != nil {
			return e
		}
		defer s.Diagnostics.Close()
	}
	if c.Plugin.Path != "" {
		s.Connector, e = connector.New(ctx, c.Plugin.Path, c.Plugin.Digest)
		if e != nil {
			return e
		}
		defer s.Connector.Close()
	}
	if e = s.Ledger.Recover(ctx, db, sqlite); e != nil {
		return errors.New("pending database records require reconciliation")
	}
	probes := probe.New(db, sqlite, rt, s.Connector, j)
	s.ReportFailure = probes.Report
	s.DisableQueue = probes.QueueLoad
	servers := []*http.Server{{Addr: c.Server.Address(), Handler: s.Handler()}}
	if e = s.Drain(ctx); e != nil {
		return errors.New("journal replay failed")
	}
	s.MetricsLog.Info("request log recovery complete", "pending_bytes", j.Stats().PendingBytes)
	if e = rt.Reload(ctx, db, sqlite); e != nil {
		return errors.New("post-recovery snapshot rejected")
	}
	if c.Console.Enabled {
		h, err := console.Handler(db, sqlite, c, s.Connector, s.Publish, s)
		if err != nil {
			return err
		}
		servers = append(servers, &http.Server{Addr: c.Console.Address(), Handler: h})
	}
	var listeners []net.Listener
	for _, srv := range servers {
		ln, err := net.Listen("tcp", srv.Addr)
		if err != nil {
			return err
		}
		defer ln.Close()
		listeners = append(listeners, ln)
		srv.ErrorLog = slog.NewLogLogger(logger(levels.HTTP).Handler(), slog.LevelError)
		srv.ReadHeaderTimeout = 10 * time.Second
		srv.IdleTimeout = 90 * time.Second
		srv.MaxHeaderBytes = 64 << 10
		srv.Protocols = new(http.Protocols)
		srv.Protocols.SetHTTP1(true)
		srv.Protocols.SetUnencryptedHTTP2(true)
	}
	slog.Info("gateway ready", "version", version, "address", c.Server.Address(), "console", c.Console.Enabled)
	work, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { probes.Run(work) })
	wg.Go(func() { rankings.Run(work, db, sqlite) })
	if s.Connector != nil {
		wg.Go(func() {
			oauth.Run(work, db, sqlite, s.Connector, s.Publish)
		})
	}
	wg.Go(func() { s.Run(work, time.Duration(c.Runtime.Interval)*time.Second) })
	failures := make(chan error, len(servers))
	for i, srv := range servers {
		wg.Go(func() { failures <- srv.Serve(listeners[i]) })
	}
	select {
	case <-ctx.Done():
	case e = <-failures:
	}
	slog.Info("gateway draining")
	grace, end := context.WithTimeout(context.Background(), time.Duration(c.Server.Grace)*time.Second)
	defer end()
	s.Close()
	for _, srv := range servers {
		if err := srv.Shutdown(grace); err != nil {
			srv.Close()
			e = errors.Join(e, err)
		}
	}
	stop()
	wg.Wait()
	drain, finish := context.WithTimeout(context.Background(), time.Duration(c.Log.Drain)*time.Second)
	defer finish()
	return errors.Join(e, s.Drain(drain))
}
