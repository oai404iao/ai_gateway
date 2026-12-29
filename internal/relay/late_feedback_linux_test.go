package relay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/providertest"
	"github.com/oai404iao/ai_gateway/internal/quota"
)

func TestLateCredentialFeedback(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			entered <- struct{}{}
			<-release
			io.WriteString(w, `{"id":"old","usage":{"input_tokens":4,"output_tokens":1}}`)
		case 2:
			entered <- struct{}{}
			<-release
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"code":"invalid_token"}}`)
		case 3:
			w.Header().Set("Retry-After", "300")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"code":"rate_limit_exceeded"}}`)
		case 4:
			if r.Header.Get("X-Workspace-ID") != "B" {
				t.Error("wrong replacement account")
			}
			io.WriteString(w, `{"usage":{"input_tokens":4,"output_tokens":1}}`)
		default:
			t.Error("unexpected replay")
		}
	}))
	defer up.Close()
	defer resume()
	s := publicationService(t, up.URL)
	ctx := provider.WithRegistry(t.Context(), providertest.Registry(up.URL))
	cid := uuid.NewString()
	now := "now()"
	if s.SQLite {
		now = "ag_now()"
	}
	change := func(q string) {
		t.Helper()
		_, err := s.DB.Exec(strings.NewReplacer("@id", cid, "@now", now, "@base", up.URL, "@provider", providertest.Kind).Replace(q))
		check(t, err)
		check(t, s.Runtime.Publish(ctx, s.DB, s.SQLite))
	}
	change(`INSERT INTO upstream_credentials(id,name,provider_kind,kind,allowed_base_urls) VALUES('@id','subscription','@provider','oauth','["@base"]');
 INSERT INTO oauth_credentials(provider_kind,provider_data,credential_id,label,account_id,access_token,refresh_token,last_refreshed_at,available_models) VALUES('@provider','{"workspace_id":"A"}','@id','test','A','initial','refresh',@now,'["upstream-alias"]');
 UPDATE upstream_accesses SET provider_kind='@provider',updated_at=@now;
 UPDATE upstream_channels SET credential_id='@id',updated_at=@now;
 UPDATE channel_capabilities SET enabled=false,updated_at=@now WHERE operation!='responses'`)
	observe := func() {
		t.Helper()
		tx, err := s.DB.Begin()
		check(t, err)
		defer tx.Rollback()
		var rev string
		check(t, tx.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, cid).Scan(&rev))
		q := included()
		q.ObservedAt = time.Now()
		check(t, quota.Apply(ctx, tx, s.SQLite, cid, rev, q, q.ObservedAt.Add(time.Hour)))
		check(t, tx.Commit())
		check(t, s.Runtime.Reload(ctx, s.DB, s.SQLite))
	}
	observe()
	h := s.Handler()
	defer s.Close()
	start := func() <-chan *httptest.ResponseRecorder {
		t.Helper()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- postPermit(h) }()
		select {
		case <-entered:
		case w := <-done:
			t.Fatalf("request never dispatched: %d", w.Code)
		}
		return done
	}
	success, rejected := start(), start()
	change(`UPDATE oauth_credentials SET access_token='rotated',refresh_generation=refresh_generation+1,updated_at=@now;
 UPDATE models SET input_unit_price='9',updated_at=@now`)
	if w := postPermit(h); w.Code != 503 || calls.Load() != 2 {
		t.Fatal("unbound request trusted pre-refresh quota", w.Code, calls.Load())
	}
	change(`UPDATE oauth_credentials SET access_token='initial',refresh_generation=refresh_generation+1,updated_at=@now`)
	observe()
	resume()
	if w := <-success; w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"old"`) {
		t.Fatal("admitted response lost", w.Code)
	}
	var reauth bool
	first := <-rejected
	check(t, s.DB.QueryRow(`SELECT reauth_required FROM oauth_credentials`).Scan(&reauth))
	if first.Code != 401 || reauth || calls.Load() != 2 {
		t.Fatalf("late 401: status=%d reauth=%t calls=%d", first.Code, reauth, calls.Load())
	}
	var charged bool
	check(t, s.DB.QueryRow(`SELECT count(*)=1 FROM request_settlements WHERE cost_amount='0.006'`).Scan(&charged))
	if !charged {
		t.Fatal("in-flight response did not settle at its original price")
	}
	if w := postPermit(h); w.Code != 429 {
		t.Fatal(w.Code)
	}
	change(`UPDATE oauth_credentials SET access_token='next',refresh_generation=refresh_generation+1,updated_at=@now`)
	observe()
	if w := postPermit(h); w.Code != 503 || calls.Load() != 3 {
		t.Fatal("same-account refresh bypassed mandatory wait", w.Code, calls.Load())
	}
	change(`UPDATE oauth_credentials SET account_id='B',provider_data='{"workspace_id":"B"}',updated_at=@now`)
	observe()
	if w := postPermit(h); w.Code != 200 || calls.Load() != 4 {
		t.Fatal("replacement inherited cooldown", w.Code, calls.Load())
	}
	check(t, s.Drain(ctx))
	var receipts, zeros, oldPrice, newPrice, intents int
	check(t, s.DB.QueryRow(`SELECT count(*),count(*) FILTER(WHERE s.cost_amount='0'),
 count(*) FILTER(WHERE s.cost_amount='0.006'),count(*) FILTER(WHERE s.cost_amount='0.038'),
 (SELECT count(*) FROM request_intents) FROM request_settlements s JOIN request_metering_facts f ON f.id=s.request_id
 WHERE f.upstream_credential_id=$1`, cid).Scan(&receipts, &zeros, &oldPrice, &newPrice, &intents))
	if receipts != 4 || zeros != 2 || oldPrice != 1 || newPrice != 1 || intents != 0 {
		t.Fatalf("receipts=%d zero=%d old=%d new=%d intents=%d", receipts, zeros, oldPrice, newPrice, intents)
	}
}
