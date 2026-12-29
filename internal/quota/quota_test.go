//go:build linux

package quota

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestSQLiteQuota(t *testing.T) {
	testQuota(t, testutil.SQLite(t), true)
}

func TestPostgresQuota(t *testing.T) {
	testQuota(t, testutil.Postgres(t), false)
}

func testQuota(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	id, actor := uuid.NewString(), uuid.NewString()
	exec := func(q string, args ...any) { t.Helper(); _, err := db.ExecContext(ctx, q, args...); check(t, err) }
	stamp := func(at time.Time) any {
		if sqlite {
			return at.Format("2006-01-02T15:04:05.000000Z")
		}
		return at
	}
	exec(`INSERT INTO users(id,display_name) VALUES($1,'Operator')`, actor)
	exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,allowed_base_urls) VALUES($1,'Test','oauth','codex','["https://example.test"]')`, id)
	exec(`INSERT INTO oauth_credentials(provider_kind,credential_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at,refresh_generation,last_error_code)
 VALUES('codex',$1,'Test','A','test','test','test',$2,3,'previous')`, id, stamp(base))
	var rev string
	check(t, db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, id).Scan(&rev))
	apply := func(at time.Time, snapshot provider.QuotaSnapshot) error {
		tx, err := db.BeginTx(ctx, nil)
		check(t, err)
		defer tx.Rollback()
		snapshot.ObservedAt = at
		err = Apply(ctx, tx, sqlite, id, rev, snapshot, at.Add(time.Hour))
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	exec(`INSERT INTO credential_quota_snapshots(credential_id,provider_kind,credential_revision,schema_version,observed_at,fresh_until,snapshot_json)
 VALUES($1,'codex',$2,1,$3,$4,'{"observed_at":"2026-07-01T00:00:00Z"}')`, id, rev, stamp(base), stamp(base.Add(24*time.Hour)))
	if _, err := Latest(ctx, db, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("legacy snapshot visible: %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	check(t, err)
	check(t, Failure(ctx, tx, sqlite, id, rev, base, "timeout"))
	check(t, tx.Commit())
	if _, err := Latest(ctx, db, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("legacy snapshot restored after failure: %v", err)
	}
	count := int64(1)
	expiry := base.Add(30 * time.Minute)
	s := provider.QuotaSnapshot{Benefits: []provider.Benefit{{ID: "weekly", Kind: "quota_reset", Status: "available", AvailableCount: &count, ExpiresAt: &expiry}}, Funding: []provider.FundingSource{{ID: "subscription", Kind: "subscription", Availability: "exhausted"}}}
	check(t, apply(base, s))
	clock := "now()"
	if sqlite {
		clock = "ag_now()"
	}
	reobserve := func() {
		t.Helper()
		if _, err := Latest(ctx, db, id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("previous observation relabeled as current: %v", err)
		}
		if err := apply(base.Add(time.Second), s); !errors.Is(err, ErrGeneration) {
			t.Fatalf("old generation: %v", err)
		}
		check(t, db.QueryRow(`SELECT revision FROM upstream_credentials WHERE id=$1`, id).Scan(&rev))
		check(t, apply(base, s))
	}
	exec(`UPDATE oauth_credentials SET refresh_generation=refresh_generation+1,updated_at=`+clock+` WHERE credential_id=$1`, id)
	reobserve()
	toggle := func(enabled bool) {
		t.Helper()
		exec(`UPDATE upstream_credentials SET enabled=$1,revision=$2,updated_at=`+clock+` WHERE id=$3`, enabled, uuid.NewString(), id)
		reobserve()
	}
	toggle(false)
	toggle(true)
	start := func(op, benefit string, at time.Time) error {
		tx, err := db.BeginTx(ctx, nil)
		check(t, err)
		defer tx.Rollback()
		if err = BeginReset(ctx, tx, sqlite, id, rev, actor, op, benefit, at); err != nil {
			return err
		}
		return tx.Commit()
	}
	status := func(want string) {
		t.Helper()
		r, err := Latest(ctx, db, id)
		check(t, err)
		if got := r.Snapshot.Benefits[0].Status; got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	op := uuid.NewString()
	if err := start(op, "other", base); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err := start(op, "weekly", expiry); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	check(t, start(op, "weekly", base))
	check(t, apply(base.Add(time.Millisecond), s))
	status("redeeming")
	if err := start(uuid.NewString(), "weekly", base); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	tx, err = db.BeginTx(ctx, nil)
	check(t, err)
	check(t, FinishReset(ctx, tx, sqlite, op, provider.ResetResult{Outcome: "unknown"}, base.Add(time.Second)))
	check(t, tx.Commit())
	status("unknown")
	if err := start(uuid.NewString(), "weekly", base.Add(2*time.Second)); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	check(t, apply(base.Add(3*time.Second), s))
	status("available")
	if err := start(op, "weekly", base.Add(4*time.Second)); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	check(t, start(uuid.NewString(), "weekly", base.Add(4*time.Second)))
	check(t, RecoverResets(ctx, db, sqlite))
	status("unknown")
	exec(`UPDATE oauth_credentials SET account_id='B',updated_at=`+clock+` WHERE credential_id=$1`, id)
	if _, err := Latest(ctx, db, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("changed identity inherited snapshot: %v", err)
	}
	id, rev = uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO upstream_credentials(id,name,kind,provider_kind,secret,allowed_base_urls,revision) VALUES($1,'static','bearer','metered','old','["https://example.test"]',$2)`, id, rev)
	check(t, apply(base, s))
	toggle(false)
	toggle(true)
	exec(`UPDATE upstream_credentials SET allowed_base_urls='["https://example.test","https://example.org"]',revision=$1,updated_at=`+clock+` WHERE id=$2`, uuid.NewString(), id)
	reobserve()
	exec(`UPDATE upstream_credentials SET enabled=false,secret='new',revision=$1,updated_at=`+clock+` WHERE id=$2`, uuid.NewString(), id)
	exec(`UPDATE upstream_credentials SET enabled=true,revision=$1,updated_at=`+clock+` WHERE id=$2`, uuid.NewString(), id)
	if _, err := Latest(ctx, db, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("changed secret inherited snapshot: %v", err)
	}
}

func TestAuthStatus(t *testing.T) {
	now := time.Now()
	if AuthStatus(true, "uncertain", &now, now) != "reauth_required" || AuthStatus(false, "uncertain", &now, now) != "uncertain" || AuthStatus(false, "idle", &now, now) != "expired" || AuthStatus(false, "idle", nil, now) != "valid" {
		t.Fatal("wrong auth precedence")
	}
}
