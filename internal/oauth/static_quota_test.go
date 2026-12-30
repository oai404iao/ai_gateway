package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/general"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/testutil"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type keyQuota struct {
	general.Provider
	base string
}

func (p keyQuota) Descriptor() provider.Descriptor {
	d := p.Provider.Descriptor()
	d.ID = "metered_key"
	d.DefaultBase = p.base
	d.Targets = map[provider.Purpose]string{provider.Usage: p.base + "/usage", provider.Reset: p.base + "/reset"}
	return d
}

func (p keyQuota) request(ctx context.Context, s http.RoundTripper, a provider.Account, method string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, a.Base, nil)
	if err != nil {
		return err
	}
	req.Header.Set(a.Credential.Header, a.Credential.Token)
	resp, err := s.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("test upstream failure")
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
func (p keyQuota) Usage(ctx context.Context, s http.RoundTripper, a provider.Account) (provider.QuotaSnapshot, error) {
	var q provider.QuotaSnapshot
	err := p.request(ctx, s, a, "GET", &q)
	return q, err
}
func (p keyQuota) Reset(ctx context.Context, s http.RoundTripper, a provider.Account, benefit, operation string) (provider.ResetResult, error) {
	if benefit != "daily" || uuid.Validate(operation) != nil {
		return provider.ResetResult{}, errors.New("invalid operation")
	}
	var r provider.ResetResult
	err := p.request(ctx, s, a, "POST", &r)
	return r, err
}

func TestStaticQuota(t *testing.T) {
	testStaticQuota(t, testutil.SQLite(t), true)
}

func TestStaticQuotaPostgres(t *testing.T) { postgresTest(t, testStaticQuota) }

func testStaticQuota(t *testing.T, db *sql.DB, sqlite bool) {
	var err error
	var reads, resets atomic.Int32
	var failed atomic.Bool
	var skew atomic.Int64
	var delayed, canceledRead, redeem quotaBarrier
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "fixture-key" {
			t.Error("missing key")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /usage":
			reads.Add(1)
			delayed.wait()
			if canceledRead.wait() || failed.Load() {
				http.Error(w, "private error", 503)
				return
			}
			remaining := "0"
			if resets.Load() > 0 {
				remaining = "1.25"
			}
			count := int64(2)
			json.NewEncoder(w).Encode(provider.QuotaSnapshot{ObservedAt: time.Now().UTC().Add(time.Duration(skew.Load())), Benefits: []provider.Benefit{{ID: "daily", Kind: "quota_reset", Status: "available", AvailableCount: &count}}, Balances: []provider.Balance{{ID: "pool", Kind: "included", Unit: provider.Unit{Kind: "currency", Currency: "USD"}, Remaining: &remaining}}})
		case "POST /reset":
			resets.Add(1)
			redeem.wait()
			if failed.Load() {
				http.Error(w, "private error", 503)
				return
			}
			json.NewEncoder(w).Encode(provider.ResetResult{Outcome: "reset", Count: 1})
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	ctx := provider.WithRegistry(t.Context(), builtin.New(keyQuota{base: srv.URL}))
	actor, id := uuid.NewString(), uuid.NewString()
	if _, err = db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'Owner','admin')`, actor); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO upstream_credentials(id,name,kind,header_name,secret,provider_kind,allowed_base_urls,transport_kind) VALUES($1,'static','header','x-api-key','fixture-key','metered_key',$2,'go')`, id, `["`+srv.URL+`"]`); err != nil {
		t.Fatal(err)
	}
	published := 0
	h := handler{db: db, sqlite: sqlite, authenticate: func(*http.Request) (auth.Principal, error) { return auth.Principal{Role: "admin", UserID: actor}, nil }, reload: func(context.Context) error { published++; return nil }}
	mux := http.NewServeMux()
	h.actions(mux)
	post := func(action, body string, status int) string {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "POST", "/console/v1/routing/upstream-credentials/"+id+"/quota/"+action, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String(), "private error") {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if err = h.tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = h.tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	post("reset", `{"confirm":false,"benefit_id":"daily"}`, 422)
	post("reset", `{"confirm":true}`, 422)
	post("reset", `{"confirm":true,"benefit_id":"wrong"}`, 409)
	if reads.Load() != 1 || resets.Load() != 0 || published != 1 {
		t.Fatal("unexpected automatic refresh or redemption")
	}
	const confirmed = `{"confirm":true,"benefit_id":"daily"}`
	result := post("reset", confirmed, 200)
	current, err := quota.Get(ctx, db, id, time.Now())
	if err != nil || !strings.Contains(result, `"quota_refreshed":true`) || resets.Load() != 1 || reads.Load() != 2 || published != 2 || len(current.Snapshot.Balances) != 1 || *current.Snapshot.Balances[0].Remaining != "1.25" {
		t.Fatalf("missing post-reset observation: %v %s %+v", err, result, current)
	}
	failed.Store(true)
	lost := post("reset", confirmed, 200)
	if !strings.Contains(lost, `"outcome":"unknown"`) || !strings.Contains(lost, `"quota_refreshed":false`) {
		t.Fatal(lost)
	}
	post("reset", confirmed, 409)
	if reads.Load() != 3 || resets.Load() != 2 {
		t.Fatal("missing failure recheck or replayed redemption")
	}
	checkResetEvidence := func(t *testing.T, notSent bool) {
		t.Helper()
		var raw string
		var audit struct {
			NotSent bool `json:"not_sent"`
		}
		if err := db.QueryRow(`SELECT a.after_redacted FROM audit_logs a JOIN quota_reset_events e ON CAST(e.correlation_id AS TEXT)=CAST(a.correlation_id AS TEXT)
 WHERE e.credential_id=$1 AND a.action='reset_quota' AND e.outcome='unknown' AND e.completed_at IS NOT NULL AND NOT e.reconciled`, id).Scan(&raw); err != nil || json.Unmarshal([]byte(raw), &audit) != nil || audit.NotSent != notSent {
			t.Fatalf("reset evidence: %v not_sent=%v want=%v", err, audit.NotSent, notSent)
		}
	}
	checkResetEvidence(t, false)
	post("refresh", "", 502)
	if code, err := quota.LastError(ctx, db, id); err != nil || code != "quota_read_failed" {
		t.Fatal(code, err)
	}
	failed.Store(false)
	if err = h.tick(ctx, time.Now()); err != nil || reads.Load() != 5 || resets.Load() != 2 {
		t.Fatal("unknown reset requires observation only", err)
	}
	if code, err := quota.LastError(ctx, db, id); err != nil || code != "" {
		t.Fatal(code, err)
	}

	skew.Store(int64(time.Minute))
	post("refresh", "", 204)
	failed.Store(true)
	post("reset", confirmed, 200)
	post("reset", confirmed, 409)
	current, err = quota.Get(ctx, db, id, time.Now())
	if err != nil || current.Snapshot.Benefits[0].Status != "unknown" || resets.Load() != 3 {
		t.Fatalf("unconfirmed redemption with clock skew: %v %+v", err, current)
	}
	failed.Store(false)
	if err = h.tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	current, err = quota.Get(ctx, db, id, time.Now())
	if err != nil || current.Snapshot.Benefits[0].Status != "available" || resets.Load() != 3 {
		t.Fatalf("missing reconciliation: %v %+v", err, current)
	}
	before := reads.Load()
	err = redeem.stopDuring(t, ctx, func(work context.Context) error {
		_, err := h.execute(work, uuid.MustParse(id), "quota_reset", actor, "", "daily", -1)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var saved int
	if err := db.QueryRow(`SELECT count(*) FROM quota_reset_events WHERE outcome='reset' AND completed_at IS NOT NULL AND NOT reconciled`).Scan(&saved); err != nil || saved != 1 || reads.Load() != before || resets.Load() != 4 {
		t.Fatalf("reset after stop: saved=%d reads=%d want=%d resets=%d err=%v", saved, reads.Load(), before, resets.Load(), err)
	}
	t.Run("cancel_read", func(t *testing.T) {
		prior := published
		err := canceledRead.stopDuring(t, ctx, func(work context.Context) error { return h.tick(work, time.Now()) })
		if !errors.Is(err, context.Canceled) || published != prior {
			t.Fatalf("canceled quota read: err=%v extra reloads=%d", err, published-prior)
		}
	})
	if err := h.tick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Run("reset_not_sent", func(t *testing.T) {
		testutil.SetDefaultTransport(t, db, sqlite, transport.Rust)
		defer testutil.SetDefaultTransport(t, db, sqlite, transport.Go)
		work, stop := context.WithCancel(ctx)
		defer stop()
		worker := h
		worker.network.Send = func(o transport.Options, r *http.Request) (*http.Response, error) {
			if o.Kind != transport.Go {
				t.Fatalf("static quota ignored credential transport: %s", o.Kind)
			}
			tr := transport.New(o)
			defer tr.CloseIdleConnections()
			resp, err := tr.RoundTrip(r.WithContext(transport.WithSendExpiry(r.Context(), time.Now().Add(-time.Minute))))
			stop()
			if transport.Classify(err) != transport.NotSent {
				t.Fatal("expected transport refusal", err)
			}
			return resp, err
		}
		if _, err := worker.execute(work, uuid.MustParse(id), "quota_reset", actor, "", "daily", -1); err != nil {
			t.Fatal(err)
		}
		checkResetEvidence(t, true)
		if resets.Load() != 4 {
			t.Fatalf("unexpected reset POST: %d", resets.Load())
		}
	})
	delayed.check(t, ctx, h, id, func() {
		rev := uuid.NewString()
		if _, err = db.Exec(`UPDATE upstream_credentials SET allowed_base_urls=$1,revision=$2,updated_at=`+h.now()+` WHERE id=$3`, `["`+srv.URL+`","https://example.invalid"]`, rev, id); err != nil {
			t.Fatal(err)
		}
	})
}

type quotaBarrier struct {
	armed            atomic.Bool
	entered, release chan struct{}
}

func (b *quotaBarrier) wait() bool {
	if !b.armed.CompareAndSwap(true, false) {
		return false
	}
	close(b.entered)
	<-b.release
	return true
}

func (b *quotaBarrier) stopDuring(t *testing.T, ctx context.Context, run func(context.Context) error) error {
	t.Helper()
	b.entered, b.release = make(chan struct{}), make(chan struct{})
	b.armed.Store(true)
	work, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- run(work) }()
	select {
	case err := <-done:
		t.Fatalf("operation not sent: %v", err)
	case <-b.entered:
	}
	stop()
	close(b.release)
	return <-done
}

func (b *quotaBarrier) check(t *testing.T, ctx context.Context, h handler, id string, change func()) {
	t.Helper()
	b.entered, b.release = make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(b.release) })
	defer resume()
	b.armed.Store(true)
	done := make(chan error, 1)
	go func() {
		_, err := h.execute(ctx, uuid.MustParse(id), "quota", "", "", "", -1)
		done <- err
	}()
	select {
	case <-b.entered:
	case err := <-done:
		t.Fatalf("quota request not sent: %v", err)
	}
	change()
	db := h.db
	if _, err := quota.Latest(ctx, db, id); !errors.Is(err, sql.ErrNoRows) {
		t.Error("credential change promoted stale quota", err)
	}
	var rev string
	if err := db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, id).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	now := time.Now()
	fresh := provider.QuotaSnapshot{ObservedAt: now, Funding: []provider.FundingSource{{ID: "plan", Kind: "subscription", Availability: "exhausted"}}}
	if err = quota.Apply(ctx, tx, h.sqlite, id, rev, fresh, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	fresh.ObservedAt = now.Add(-time.Second)
	fresh.Funding[0].Availability = "available"
	if err = quota.Apply(ctx, tx, h.sqlite, id, rev, fresh, now.Add(time.Hour)); !errors.Is(err, quota.ErrStale) {
		t.Fatal("out-of-order quota accepted", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	resume()
	if err = <-done; !errors.Is(err, quota.ErrGeneration) {
		t.Fatal("late quota accepted", err)
	}
	current, err := quota.Get(ctx, db, id, now)
	if err != nil || current.Revision != rev || len(current.Snapshot.Funding) != 1 || current.Snapshot.Funding[0].Availability != "exhausted" {
		t.Fatal("late quota overwrote current exhaustion", err)
	}
}
