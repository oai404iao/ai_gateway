package relay_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/routing"
)

func TestSessionHeaderConflictPublication(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if v := r.Header.Values("X-Custom"); len(v) != 1 || v[0] != "local-mock-only" {
			t.Error("upstream did not receive the configured credential exactly once")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp","usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	h := s.Handler()
	publishChange(t, s, `INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls)
 SELECT ch.group_id,'custom','header','X-Custom',k.secret,k.allowed_base_urls FROM upstream_channels ch JOIN upstream_credentials k ON k.id=ch.credential_id;
 UPDATE upstream_channels SET credential_id=group_id,upstream_session_header='Session-Id',updated_at=ag_now()`)
	now := "now()"
	if s.SQLite {
		now = "ag_now()"
	}
	_, err := s.DB.Exec(`UPDATE upstream_channels SET upstream_session_header='x-cUSTOM',updated_at=` + now)
	check(t, err)
	var startup routing.Runtime
	if err := startup.Reload(t.Context(), s.DB, s.SQLite); !errors.Is(err, routing.ErrInvalidConfig) || startup.View() != nil {
		t.Fatalf("startup accepted a credential conflict: %v", err)
	}
	if err := s.Runtime.Publish(t.Context(), s.DB, s.SQLite); !errors.Is(err, routing.ErrInvalidConfig) || s.Runtime.View() != nil {
		t.Fatalf("publication did not close dispatch: %v", err)
	}
	if w := postPermit(h); w.Code != 503 || calls.Load() != 0 {
		t.Fatalf("conflict: status=%d calls=%d", w.Code, calls.Load())
	}
	publishChange(t, s, `UPDATE upstream_channels SET upstream_session_header=NULL,updated_at=ag_now()`)
	w := postPermit(h)
	check(t, s.Drain(t.Context()))
	if w.Code != 200 || calls.Load() != 1 {
		t.Fatalf("cleared: status=%d calls=%d", w.Code, calls.Load())
	}
}
