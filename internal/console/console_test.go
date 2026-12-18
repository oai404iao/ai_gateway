package console

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/settings"
	"github.com/oai404iao/ai_gateway/internal/store"
	ui "github.com/oai404iao/ai_gateway/web/console"
)

func consoleConfig(t *testing.T) (*sql.DB, config.Config) {
	t.Helper()
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	db, e := store.Open(t.Context(), "sqlite://"+dir+"/db")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if e = settings.Ensure(t.Context(), db); e != nil {
		t.Fatal(e)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	secret, _ := x509.MarshalPKCS8PrivateKey(priv)
	public, _ := x509.MarshalPKIXPublicKey(pub)
	c := config.Config{}
	c.Console.UI = ui.Assets() != nil
	c.Limits.Console = 262144
	c.Auth = auth.Config{Issuer: "gateway", Audience: "console", KeyID: "test", SigningKeyPath: dir + "/priv", VerificationKeyPath: dir + "/pub", AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	os.WriteFile(dir+"/priv", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}), 0600)
	os.WriteFile(dir+"/pub", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600)
	return db, c
}

func testConsole(t *testing.T, origins ...string) (http.Handler, *sql.DB) {
	t.Helper()
	db, c := consoleConfig(t)
	c.Console.Origins = origins
	h, e := Handler(db, true, c, nil, func(context.Context) error { return nil }, nil)
	if e != nil {
		t.Fatal(e)
	}
	return h, db
}

func TestContracts(t *testing.T) {
	h, _ := testConsole(t)
	raw, e := os.ReadFile("../../e2e/go_parity/go_contract.json")
	if e != nil {
		t.Fatal(e)
	}
	var spec struct{ Operations map[string]string }
	if e = json.Unmarshal(raw, &spec); e != nil {
		t.Fatal(e)
	}
	var retired []string
	raw, e = os.ReadFile("../../e2e/go_parity/retired_operations.json")
	if e != nil || json.Unmarshal(raw, &retired) != nil {
		t.Fatal("retirement list")
	}
	var missing []string
	for id, op := range spec.Operations {
		method, path, _ := strings.Cut(op, " ")
		req := httptest.NewRequest(method, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if slices.Contains(retired, id) {
			if w.Code != 404 {
				t.Errorf("retired %s still reachable: %d", id, w.Code)
			}
			continue
		}
		if w.Code == 404 || w.Code == 405 {
			missing = append(missing, id)
			continue
		}
		if !strings.HasPrefix(path, "/console/v1/auth/") && w.Code != 401 && w.Code != 403 {
			t.Errorf("%s unauthenticated status %d", id, w.Code)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("unmatched routes: %v", missing)
	}
}
