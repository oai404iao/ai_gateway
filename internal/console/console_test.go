package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	ui "github.com/oai404iao/ai_gateway/web/console"
)

func consoleConfig(t *testing.T) (*sql.DB, config.Config) {
	t.Helper()
	db := testutil.SQLite(t)
	c := config.Config{}
	c.Console.UI = ui.Assets() != nil
	c.Limits.Console = 262144
	c.Auth = testutil.AuthConfig(t)
	return db, c
}

func testConsole(t *testing.T, origins ...string) (http.Handler, *sql.DB) {
	t.Helper()
	db, c := consoleConfig(t)
	c.Console.Origins = origins
	console, e := Prepare(c)
	if e != nil {
		t.Fatal(e)
	}
	return console.Handler(db, true, func(context.Context) error { return nil }, nil), db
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
	var missing []string
	for id, op := range spec.Operations {
		method, path, _ := strings.Cut(op, " ")
		req := httptest.NewRequest(method, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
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
