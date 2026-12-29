package ledger

import (
	"database/sql"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestTerminalAmounts(t *testing.T) {
	t.Parallel()
	t.Run("SQLite", func(t *testing.T) {
		checkAmounts(t, testutil.SQLite(t), true)
	})
	t.Run("Postgres", func(t *testing.T) { checkAmounts(t, testutil.Postgres(t), false) })
}

func checkAmounts(t *testing.T, db *sql.DB, sqlite bool) {
	ctx := t.Context()
	seed := seedTerminal(t, db)
	for _, tc := range []struct {
		outcome, state string
		usage          *Usage
		want           string
	}{
		{"rejected", "final", seed.Usage, ""},
		{"rejected", "missing", nil, ""},
		{"failed", "missing", nil, "0"},
		{"cancelled", "missing", nil, "0"},
	} {
		e := seed
		e.Outcome, e.UsageState, e.Usage = tc.outcome, tc.state, tc.usage
		faultCheck(t, e.Meter())
		if e.CalculatedAmount != "" || e.BillableAmount != tc.want {
			t.Errorf("%s/%s: calculated %q, charged %q", tc.outcome, tc.state, e.CalculatedAmount, e.BillableAmount)
		}
	}
	invalid := seed
	invalid.Outcome = "unknown"
	if invalid.Meter() == nil {
		t.Fatal("accepted unknown outcome")
	}

	const amount = "0.10000001"
	var p Pipeline
	for _, tc := range []struct {
		outcome, upstream, delivery, state string
		usage                              *Usage
		calculated, charged                string
	}{
		{"succeeded", "completed", "delivered", "final", seed.Usage, amount, amount},
		{"succeeded", "interrupted", "delivered", "final", seed.Usage, amount, amount},
		{"succeeded", "completed", "delivered", "missing", nil, "", ""},
		{"succeeded", "completed", "delivered", "invalid", nil, "", ""},
		{"succeeded", "completed", "delivered", "partial", seed.Usage, "", ""},
		{"cancelled", "completed", "disconnected", "final", seed.Usage, amount, "0"},
		{"cancelled", "incomplete", "disconnected", "partial", seed.Usage, "", "0"},
		{"failed", "completed", "transform_failed", "final", seed.Usage, amount, "0"},
		{"failed", "failed", "delivered", "final", seed.Usage, amount, "0"},
		{"failed", "unknown", "not_committed", "final", seed.Usage, amount, "0"},
	} {
		t.Run(tc.outcome+"/"+tc.upstream+"/"+tc.state, func(t *testing.T) {
			e := seed
			e.ID = uuid.NewString()
			e.Outcome, e.UpstreamOutcome, e.DeliveryOutcome, e.UsageState, e.Usage = tc.outcome, tc.upstream, tc.delivery, tc.state, tc.usage
			faultCheck(t, e.Meter())
			if e.CalculatedAmount != tc.calculated || e.BillableAmount != tc.charged {
				t.Fatalf("unexpected amounts: %+v", e)
			}
			faultCheck(t, p.Admit(ctx, db, sqlite, e))
			faultCheck(t, p.Persist(ctx, db, sqlite, e))
			faultCheck(t, p.Persist(ctx, db, sqlite, e))
			var ok bool
			faultCheck(t, db.QueryRowContext(ctx, `SELECT f.upstream_outcome=$1 AND f.delivery_outcome=$2 AND f.usage_state=$3
 AND f.calculated_amount IS NOT DISTINCT FROM $4 AND f.cost_amount IS NOT DISTINCT FROM $5
 AND f.input_tokens IS NOT DISTINCT FROM CASE WHEN $6 THEN 1 END
 AND f.output_tokens IS NOT DISTINCT FROM CASE WHEN $6 THEN 1 END
 AND r.cost_amount IS NOT DISTINCT FROM f.cost_amount
 FROM request_metering_facts f LEFT JOIN request_settlements r ON r.request_id=f.id WHERE f.id=$7`, tc.upstream, tc.delivery, tc.state, nullable(tc.calculated), nullable(tc.charged), tc.usage != nil, e.ID).Scan(&ok))
			if !ok {
				t.Fatal("facts and receipt disagree")
			}
		})
	}
	overflow := seed
	overflow.ID = uuid.NewString()
	overflow.UpstreamOutcome, overflow.DeliveryOutcome, overflow.UsageState = "completed", "delivered", "final"
	overflow.Usage = &Usage{InputTokens: math.MaxInt64}
	admit(t, db, sqlite, &overflow)
	faultCheck(t, p.Persist(ctx, db, sqlite, overflow))
	var unknown bool
	faultCheck(t, db.QueryRowContext(ctx, `SELECT amount_state='unknown' AND calculated_amount IS NULL AND input_tokens=9223372036854775807 FROM request_metering_facts WHERE id=$1`, overflow.ID).Scan(&unknown))
	if !unknown {
		t.Fatal("unrepresentable amount did not retain usage for reconciliation")
	}
	var balance, quota string
	faultCheck(t, db.QueryRowContext(ctx, `SELECT CAST(u.balance_amount AS TEXT),CAST(k.quota_used_amount AS TEXT) FROM users u JOIN api_keys k ON k.user_id=u.id WHERE k.id=$1`, seed.APIKeyID).Scan(&balance, &quota))
	if balance != "9999999999999999.79999997" || quota != "0.20000002" || p.Stats().Settled != 7 {
		t.Fatal(balance, quota, p.Stats())
	}
	edge := seed
	edge.ID = uuid.NewString()
	edge.Price.UnitTokens = 1_000_000_000_000_000_000
	edge.Price.InputUnitPrice = "0.000000005"
	edge.Price.OutputUnitPrice = "0.000000000001"
	edge.Usage = &Usage{InputTokens: edge.Price.UnitTokens, OutputTokens: 1}
	admit(t, db, sqlite, &edge)
	faultCheck(t, p.Persist(ctx, db, sqlite, edge))
	var exact bool
	faultCheck(t, db.QueryRow(`SELECT f.billing_version=2 AND f.calculated_amount='0.00000001' AND r.cost_amount=f.calculated_amount AND k.quota_used_amount='0.20000003' AND u.balance_amount='9999999999999999.79999996' FROM request_metering_facts f JOIN request_settlements r ON r.request_id=f.id JOIN api_keys k ON k.id=f.api_key_id JOIN users u ON u.id=f.user_id WHERE f.id=$1`, edge.ID).Scan(&exact))
	if !exact {
		t.Fatal("lost fraction above half")
	}
}

func TestPartialUsageNeverCharges(t *testing.T) {
	t.Parallel()
	db := testutil.SQLite(t)
	e := seedTerminal(t, db)
	e.UpstreamOutcome, e.DeliveryOutcome, e.UsageState = "completed", "delivered", "partial"
	admit(t, db, true, &e)
	var p Pipeline
	if e.BillableAmount != "" || e.CalculatedAmount != "" {
		t.Fatal(e)
	}
	faultCheck(t, p.Persist(t.Context(), db, true, e))
	if stats := p.Stats(); stats.Committed != 1 || stats.Settled != 0 {
		t.Fatalf("expected one uncharged partial record, got %+v", stats)
	}
}

func TestZeroReceiptsSkipAccountWrites(t *testing.T) {
	t.Parallel()
	t.Run("SQLite", func(t *testing.T) {
		db := testutil.SQLite(t)
		seed := seedTerminal(t, db)
		execFixture(t, db, `CREATE TRIGGER no_user BEFORE UPDATE ON users BEGIN SELECT RAISE(ABORT,'user write'); END;CREATE TRIGGER no_key BEFORE UPDATE ON api_keys BEGIN SELECT RAISE(ABORT,'key write'); END`)
		checkZero(t, db, true, seed)
	})
	t.Run("Postgres", func(t *testing.T) {
		db := testutil.Postgres(t)
		seed := seedTerminal(t, db)
		execFixture(t, db, `CREATE FUNCTION no_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'write';END $$;CREATE TRIGGER no_user BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION no_write();CREATE TRIGGER no_key BEFORE UPDATE ON api_keys FOR EACH ROW EXECUTE FUNCTION no_write()`)
		checkZero(t, db, false, seed)
	})
}
func checkZero(t *testing.T, db *sql.DB, sqlite bool, e Event) {
	var p Pipeline
	e.Usage = &Usage{}
	for _, outcome := range []string{"succeeded", "cancelled", "failed"} {
		e.ID = uuid.NewString()
		e.Outcome = outcome
		admit(t, db, sqlite, &e)
		faultCheck(t, p.Finish(t.Context(), db, sqlite, e))
	}
	var n int
	faultCheck(t, db.QueryRow(`SELECT count(*) FROM request_settlements WHERE cost_amount='0'`).Scan(&n))
	if n != 3 {
		t.Fatal(n)
	}
}
