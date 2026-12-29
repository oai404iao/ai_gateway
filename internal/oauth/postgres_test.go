package oauth

import (
	"crypto/rand"
	"database/sql"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestFlowPostgres(t *testing.T)    { t.Parallel(); postgresTest(t, testFlow) }
func TestRefreshPostgres(t *testing.T) { t.Parallel(); postgresTest(t, testRefresh) }
func postgresTest(t *testing.T, test func(*testing.T, *sql.DB, bool)) {
	t.Helper()
	if os.Getenv("OAUTH_TEST_POSTGRES") != "1" {
		t.Skip("set OAUTH_TEST_POSTGRES=1 to run against a disposable local PostgreSQL container")
	}
	if os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES") != "" {
		test(t, testutil.Postgres(t), false)
		return
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if host := os.Getenv("DOCKER_HOST"); host != "" && !strings.HasPrefix(host, "unix://") {
		t.Fatal("requires local Docker")
	}
	if !strings.HasPrefix(docker("context", "inspect", "--format", "{{.Endpoints.docker.Host}}"), "unix://") {
		t.Fatal("requires local Docker")
	}
	password := rand.Text()
	id := docker("run", "-d", "--rm", "--pull=never", "--tmpfs", "/var/lib/postgresql", "-e", "POSTGRES_PASSWORD="+password, "-p", "127.0.0.1::5432", "postgres:18.4-alpine")
	defer docker("rm", "-f", id)
	address := docker("port", id, "5432/tcp")
	if !strings.HasPrefix(address, "127.0.0.1:") {
		t.Fatal("requires loopback")
	}
	deadline := time.Now().Add(20 * time.Second)
	for exec.Command("docker", "exec", id, "pg_isready", "-h", "127.0.0.1", "-U", "postgres").Run() != nil {
		if time.Now().After(deadline) {
			t.Fatal("database not ready")
		}
		time.Sleep(200 * time.Millisecond)
	}
	db, err := store.Open(t.Context(), "postgres://postgres:"+password+"@"+address+"/postgres?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	test(t, db, false)
}
