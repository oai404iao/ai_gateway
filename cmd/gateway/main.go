package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/store"
)

const version = "0.16.3"

func main() {
	syscall.Umask(0077)
	signal.Ignore(syscall.SIGPIPE)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdin); err != nil {
		fmt.Fprintln(&stderr, "gateway command failed:", err)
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
	f.SetOutput(io.Discard)
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		if errors.Is(err, flag.ErrHelp) {
			f.SetOutput(&stderr)
			f.PrintDefaults()
			return err
		}
		if cmd == "serve" {
			logger(slog.LevelError).Error("gateway startup failed", "stage", "arguments")
		}
		if err == nil {
			return errors.New("unexpected positional argument")
		}
		// flag errors can quote the entire option or its value.
		if name, ok := strings.CutPrefix(err.Error(), "flag needs an argument: -"); ok && f.Lookup(name) != nil {
			return err
		}
		if strings.HasPrefix(err.Error(), "invalid boolean value ") {
			return errors.New("invalid boolean value for -password-stdin")
		}
		return errors.New("unknown flag or invalid flag syntax")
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
		dsn := url.URL{Scheme: "sqlite", Path: filepath.Join(abs, "database/gateway.sqlite")}
		if e = store.RestoreSQLite(ctx, *source, dsn.String()); e != nil {
			return errors.Join(e, syscall.Rmdir(abs))
		}
		return nil
	}
	cfg, e := config.Load(*path)
	if e != nil {
		if cmd == "serve" {
			logger(slog.LevelError).Error("gateway startup failed", "stage", "configuration")
			var pathErr *os.PathError
			if errors.As(e, &pathErr) {
				return fmt.Errorf("cannot read configuration or password file: %w", pathErr.Err)
			}
		}
		return e
	}
	slog.SetDefault(logger(cfg.Observability.Filter.Gateway))
	sqlite := strings.HasPrefix(cfg.Database.URL, "sqlite:")
	if cmd == "backup-sqlite" {
		if *dest == "" || !sqlite {
			return errors.New("SQLite and destination required")
		}
		return store.BackupSQLite(ctx, cfg.Database.URL, *dest)
	}
	if cmd == "serve" {
		return serve(ctx, cfg, sqlite)
	}
	if !*stdin {
		return errors.New("password-stdin required")
	}
	if strings.TrimSpace(*email) == "" {
		return errors.New("email required")
	}
	if cmd == "bootstrap-admin" && strings.TrimSpace(*name) == "" {
		return errors.New("display-name required")
	}
	b, e := io.ReadAll(io.LimitReader(in, 1027))
	defer clear(b)
	if e != nil || len(b) > 1026 {
		return errors.New("invalid password input")
	}
	password := strings.TrimRight(string(b), "\r\n")
	if len(password) < 12 || len(password) > 1024 {
		return errors.New("invalid password input")
	}
	db, e := openDatabase(ctx, cfg, sqlite)
	if e != nil {
		return e
	}
	defer db.Close()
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
