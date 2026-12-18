//go:build linux

package quota

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestSQLiteQuota(t *testing.T) {
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "test.sqlite"))
	check(t, err)
	defer db.Close()
	testQuota(t, db, true)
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
	exec(`INSERT INTO upstream_credentials(id,name,kind,connector_kind,allowed_base_urls) VALUES($1,'Test','codex_oauth','codex','["https://example.test"]')`, id)
	exec(`INSERT INTO codex_oauth_credentials(channel_id,label,account_id,id_token,access_token,refresh_token,last_refreshed_at,refresh_generation,last_error_code)
 VALUES($1,'Test','A','test','test','test',$2,3,'previous')`, id, stamp(base))
	apply := func(at time.Time, gen int64, raw []byte, commit bool) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		err = Apply(ctx, tx, sqlite, id, gen, at, raw)
		if err != nil || !commit {
			return err
		}
		return tx.Commit()
	}
	sample := func(primary, secondary int, used int) []byte {
		doc := map[string]any{"allowed": true, "limit_reached": false, "primary_used_percent": used, "primary_window_seconds": 18000, "primary_reset_at": base.Add(time.Duration(primary+18000) * time.Second), "reset_credits_available": 2}
		if secondary >= 0 {
			doc["secondary_used_percent"] = used
			doc["secondary_window_seconds"] = 604800
			doc["secondary_reset_at"] = base.Add(time.Duration(secondary+604800) * time.Second)
		}
		raw, err := json.Marshal(doc)
		check(t, err)
		return raw
	}
	count := func(query string, want int) {
		t.Helper()
		var n int
		check(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+query).Scan(&n))
		if n != want {
			t.Fatalf("%s: got %d, want %d", query, n, want)
		}
	}
	status := func(want string) {
		t.Helper()
		var got string
		check(t, db.QueryRow(`SELECT runtime_status FROM codex_oauth_credentials WHERE channel_id=$1`, id).Scan(&got))
		if got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
	observe := func(at, primary, secondary, used int) {
		t.Helper()
		check(t, apply(base.Add(time.Duration(at)*time.Second), 3, sample(primary, secondary, used), true))
	}
	event := func(at, windows int, outcome string) {
		t.Helper()
		exec(`INSERT INTO codex_quota_reset_events(id,credential_id,actor_user_id,requested_at,outcome,windows_reset,correlation_id) VALUES($1,$2,$3,$4,$5,$6,$7)`, uuid.NewString(), id, actor, stamp(base.Add(time.Duration(at)*time.Second)), outcome, windows, uuid.NewString())
	}
	for _, raw := range []string{`{}`, `{"allowed":true,"limit_reached":false,"primary_used_percent":0}`, `{"allowed":true,"limit_reached":false,"reset_credits_available":-1}`, string(sample(0, 0, 101))} {
		if err := apply(base, 3, []byte(raw), true); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid update: %v", err)
		}
	}
	if err := apply(base, 2, sample(0, 0, 5), true); !errors.Is(err, ErrGeneration) {
		t.Fatalf("generation mismatch: %v", err)
	}
	check(t, apply(base, 3, sample(0, 0, 10), false))
	count("codex_quota_window_periods", 0)
	observe(1, 0, 0, 0)
	observe(601, 600, 600, 0)
	count("codex_quota_window_periods", 2)
	observe(602, 600, 600, 95)
	status("draining")
	observe(600, 0, 0, 1)
	status("draining")
	count("codex_quota_window_periods WHERE last_used_percent=95", 2)
	observe(690, 690, 690, 30)
	count("codex_quota_window_periods", 2)
	status("active")
	observe(700, 691, 691, 20)
	count("codex_quota_window_periods WHERE reset_reason='openai_official'", 2)
	event(900, 2, "already_redeemed")
	observe(1801, 1800, 1800, 0)
	count("codex_quota_window_periods WHERE reset_reason='manual'", 2)
	count("codex_quota_reset_events WHERE primary_applied_at IS NOT NULL AND secondary_applied_at IS NOT NULL", 1)
	event(19710, 1, "reset")
	observe(19711, 19710, 19710, 0)
	count("codex_quota_window_periods WHERE reset_reason='natural' AND ended_at=scheduled_reset_at", 1)
	count("codex_quota_window_periods WHERE reset_reason='manual'", 3)
	count("codex_quota_reset_events WHERE primary_applied_at IS NULL AND secondary_applied_at IS NOT NULL", 1)
	observe(19712, 19710, 19710, 12)
	event(21000, 1, "reset")
	observe(21001, 21000, 21000, 0)
	count("codex_quota_window_periods WHERE reset_reason='manual'", 4)
	count("codex_quota_window_periods WHERE reset_reason='openai_official'", 3)
	count("codex_quota_window_periods WHERE ended_at IS NULL", 2)
	check(t, apply(base.Add(7*time.Hour), 3, []byte(`{"allowed":false,"limit_reached":false}`), true))
	status("unavailable")
	count("codex_oauth_credentials WHERE last_error_code IS NULL AND primary_reset_at IS NULL AND quota_reset_credits_available IS NULL", 1)
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	exec(`UPDATE codex_oauth_credentials SET updated_at=`+now+`,reauth_required=TRUE,last_error_code='expired' WHERE channel_id=$1`, id)
	observe(26000, 21000, -1, 10)
	status("unavailable")
	count("codex_oauth_credentials WHERE last_error_code='expired'", 1)
	exec(`UPDATE codex_oauth_credentials SET updated_at=`+now+`,enabled=FALSE WHERE channel_id=$1`, id)
	observe(27000, 21000, -1, 10)
	status("disabled")
}
