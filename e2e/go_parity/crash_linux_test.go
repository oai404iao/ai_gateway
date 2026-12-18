package e2e

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteRestartWithPermissiveParent(t *testing.T) {
	bin := os.Getenv("GATEWAY_PARITY_SQLITE_BIN")
	if bin == "" {
		t.Skip("set GATEWAY_PARITY_SQLITE_BIN to exercise CLI crash recovery")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("gateway must be an absolute path")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "db"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "db", "gateway.sqlite")
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cfg := fmt.Sprintf("[server]\nport=%d\n[database]\nurl=%q\n", port, "sqlite://"+path)
	if err := os.WriteFile(filepath.Join(dir, "gateway.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `umask 022; exec "$1" gateway.toml`, "test", bin)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	client := &http.Client{Transport: &http.Transport{}, Timeout: time.Second}
	defer client.CloseIdleConnections()
	url := "http://" + addr
	for {
		res, err := client.Get(url + "/health")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 204 {
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	for _, suffix := range []string{"-wal", "-shm"} {
		info, err := os.Stat(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("unsafe %s mode %v", suffix, info.Mode())
		}
	}
	stop := startGateway(t, client, bin, dir, url)
	stop()
}
