package e2e

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestQuotaStorage(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		testQuotaStorage(t, "sqlite://"+filepath.Join(dir, "quota.sqlite"), true)
	})
	t.Run("Postgres", func(t *testing.T) { parityBinary(t); dsn, _ := temporaryPostgres(t); testQuotaStorage(t, dsn, false) })
}
func testQuotaStorage(t *testing.T, dsn string, sqlite bool) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(ctx, dsn)
	must(err)
	defer db.Close()
	exec := func(q string, a ...any) { t.Helper(); _, err := db.ExecContext(ctx, q, a...); must(err) }
	type key struct{ id, rev string }
	create := func(kind string) key {
		k := key{uuid.NewString(), uuid.NewString()}
		exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls,secret,revision) VALUES($1,'key','bearer',$2,'["https://example.test"]','fixture',$3)`, k.id, kind, k.rev)
		return k
	}
	a, b := create("one"), create("one")
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := now.AddDate(0, 1, 0)
	expiry := now.Add(time.Hour)
	amount := "9999999999999999999.00123"
	s := provider.QuotaSnapshot{
		Limits: []provider.Limit{
			{ID: "monthly", Period: provider.Period{Kind: "billing_cycle", ResetAt: &end}, Unit: provider.Unit{Kind: "credit", CreditID: "points"}, Used: &amount, State: "available"},
			{ID: "unknown", Period: provider.Period{Kind: "unknown"}, Unit: provider.Unit{Kind: "token"}, State: "unknown"},
		},
		Balances: []provider.Balance{{ID: "balance", Kind: "purchased", Unit: provider.Unit{Kind: "currency", Currency: "USD"}, Remaining: &amount}},
	}
	write := func(k key, at time.Time, code string) error {
		tx, err := db.BeginTx(ctx, nil)
		must(err)
		defer tx.Rollback()
		s.ObservedAt = at
		if code != "" {
			err = quota.Failure(ctx, tx, sqlite, k.id, k.rev, at, code)
		} else {
			err = quota.Apply(ctx, tx, sqlite, k.id, k.rev, s, expiry)
		}
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	must(write(a, now.Add(2*time.Second), "timeout"))
	msg, err := quota.LastError(ctx, db, a.id)
	must(err)
	if msg != "timeout" {
		t.Fatal(msg)
	}
	must(write(a, now.Add(time.Second), ""))
	msg, err = quota.LastError(ctx, db, a.id)
	must(err)
	if msg != "" {
		t.Fatalf("old error after recovery: %s", msg)
	}
	if _, err = db.ExecContext(ctx, `UPDATE credential_quota_snapshots SET snapshot_json='broken' WHERE credential_id=$1`, a.id); err == nil {
		t.Fatal("malformed snapshot accepted")
	}
	amount = "0"
	expiry = now.Add(2 * time.Minute)
	must(write(b, now.Add(2*time.Second), ""))
	rows, err := quota.Load(ctx, db, now.Add(time.Minute))
	must(err)
	if len(rows) != 2 || !rows[b.id].FreshUntil.Equal(expiry) || *rows[b.id].Snapshot.Balances[0].Remaining != "0" || *rows[a.id].Snapshot.Balances[0].Remaining != "9999999999999999999.00123" {
		t.Fatalf("independent credential balances: %+v", rows)
	}
	rows, err = quota.Load(ctx, db, expiry)
	must(err)
	if len(rows) != 1 || !rows[a.id].FreshUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("credential freshness: %+v", rows)
	}
	expiry = now.Add(time.Hour)
	must(write(a, now.Add(3*time.Second), ""))
	if !errors.Is(write(a, now, ""), quota.ErrStale) || !errors.Is(write(a, now, "timeout"), quota.ErrStale) {
		t.Fatal("stale write accepted")
	}
	end = end.AddDate(0, 1, 0)
	amount = "1"
	must(write(a, now.Add(4*time.Second), ""))
	h, err := quota.History(ctx, db, a.id, 100)
	must(err)
	if len(h) != 2 || h[0].PeriodStart != nil || !h[0].PeriodEnd.Equal(end) || *h[0].Used != "1" || *h[1].Used != "0" {
		t.Fatalf("history: %+v", h)
	}
	must(write(a, now.Add(5*time.Second), "timeout"))
	_, err = quota.Get(ctx, db, a.id, now.Add(time.Minute))
	must(err)
	_, err = quota.Get(ctx, db, a.id, expiry)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("expired snapshot", err)
	}
	exec(`UPDATE upstream_credentials SET revision=$1 WHERE id=$2`, uuid.NewString(), a.id)
	if !errors.Is(write(a, now.Add(time.Minute), ""), quota.ErrGeneration) {
		t.Fatal("stale revision accepted")
	}
	_, err = quota.Get(ctx, db, a.id, now.Add(time.Minute))
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("old revision visible", err)
	}
	period := &s.Limits[0].Period
	start := end.AddDate(0, -1, 0)
	period.Start, period.ResetAt = &start, nil
	must(write(b, now.Add(6*time.Second), ""))
	period.ResetAt = &end
	amount = "2"
	must(write(b, now.Add(7*time.Second), ""))
	period.ResetAt = nil
	amount = "3"
	must(write(b, now.Add(8*time.Second), ""))
	period.Start, period.ResetAt = &now, &start
	amount = "4"
	must(write(b, now.Add(9*time.Second), ""))
	period.Start = nil
	amount = "5"
	must(write(b, now.Add(10*time.Second), ""))
	h, err = quota.History(ctx, db, b.id, 100)
	must(err)
	if len(h) != 2 || !h[0].PeriodStart.Equal(now) || !h[0].PeriodEnd.Equal(start) || *h[0].Used != "5" ||
		!h[1].PeriodStart.Equal(start) || !h[1].PeriodEnd.Equal(end) || *h[1].Used != "3" {
		t.Fatalf("partial period updates: %+v", h)
	}

	reset := now.Add(time.Hour)
	period.Start = &reset
	amount = "1"
	must(write(b, now.Add(11*time.Second), ""))
	period.Start = nil
	amount = "2"
	must(write(b, now.Add(12*time.Second), ""))
	h, err = quota.History(ctx, db, b.id, 100)
	must(err)
	if len(h) != 3 || !h[0].PeriodStart.Equal(reset) || *h[0].Used != "2" || !h[1].PeriodStart.Equal(now) || *h[1].Used != "5" {
		t.Fatalf("reset with unchanged deadline: %+v", h)
	}
}
