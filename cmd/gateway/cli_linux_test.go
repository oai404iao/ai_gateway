package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cliConfig(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	db := filepath.Join(root, "db", "gateway.sqlite")
	check(t, os.Mkdir(filepath.Dir(db), 0700))
	cfg := filepath.Join(root, "config.toml")
	check(t, os.WriteFile(cfg, fmt.Appendf(nil, "[database]\nurl=%q\n", "sqlite://"+db), 0600))
	return cfg, db
}

func TestAdminCLIValidatesBeforeOpeningDatabase(t *testing.T) {
	for _, tc := range []struct {
		label, command, email, name, password string
		stdin                                 bool
	}{
		{"bootstrap missing flag", "bootstrap-admin", "admin@example.test", "Admin", "test password", false},
		{"reset missing flag", "reset-admin-password", "admin@example.test", "", "test password", false},
		{"bootstrap email", "bootstrap-admin", " ", "Admin", "test password", true},
		{"bootstrap display name", "bootstrap-admin", "admin@example.test", " ", "test password", true},
		{"reset email", "reset-admin-password", "", "", "test password", true},
		{"short password", "bootstrap-admin", "admin@example.test", "Admin", "short\r\n", true},
		{"long password", "reset-admin-password", "admin@example.test", "", strings.Repeat("x", 1025), true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			cfg, db := cliConfig(t)
			args := []string{tc.command, "--config", cfg, "--email", tc.email, "--display-name", tc.name}
			if tc.stdin {
				args = append(args, "--password-stdin")
			}
			if err := run(t.Context(), args, strings.NewReader(tc.password)); err == nil {
				t.Fatal("accepted invalid admin input")
			}
			entries, err := os.ReadDir(filepath.Dir(db))
			check(t, err)
			if len(entries) != 0 {
				t.Fatalf("rejected command created %v", entries)
			}
		})
	}
}

func TestRestoreSQLiteRetry(t *testing.T) {
	root := t.TempDir()
	cfg, db := cliConfig(t)
	ctx := t.Context()
	check(t, run(ctx, []string{"bootstrap-admin", "--config", cfg, "--email", "admin@example.test",
		"--display-name", "Admin", "--password-stdin"}, strings.NewReader("test password\r\n")))
	check(t, run(ctx, []string{"reset-admin-password", "--config", cfg, "--email", "admin@example.test",
		"--password-stdin"}, strings.NewReader("new password\n")))
	id, err := os.ReadFile(db + ".identity")
	check(t, err)
	snapshot := filepath.Join(root, "snapshot")
	dest := filepath.Join(root, "restored%20db")
	restore := func() error {
		return run(ctx, []string{"restore-sqlite", "--source", snapshot, "--destination", dest}, nil)
	}
	if restore() == nil {
		t.Fatal("accepted missing snapshot")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatalf("failed restore left destination: %v", err)
	}
	check(t, run(ctx, []string{"backup-sqlite", "--config", cfg, "--destination", snapshot}, nil))
	check(t, restore())
	if restore() == nil {
		t.Fatal("overwrote existing restore")
	}
	check(t, run(ctx, []string{"verify-sqlite-restore", filepath.Join(dest, "database/gateway.sqlite"), string(id)}, nil))
	dest = t.TempDir()
	if restore() == nil {
		t.Fatal("accepted existing empty destination")
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
		t.Fatalf("changed existing destination: %v %v", entries, err)
	}
}
