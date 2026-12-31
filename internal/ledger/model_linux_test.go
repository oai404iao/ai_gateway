package ledger

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	sqlite3 "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func modelFixture(t *testing.T) (*sql.DB, Event) {
	t.Helper()
	db := testutil.SQLite(t)
	db.SetMaxOpenConns(1)
	e := seedTerminal(t, db)
	faultCheck(t, e.Meter())
	return db, e
}

// WALHook reports an error after commit. CommitHook vetoes the write before then.
func commitFault(t *testing.T, db *sql.DB, fault string) {
	t.Helper()
	conn, err := db.Conn(t.Context())
	faultCheck(t, err)
	defer conn.Close()
	faultCheck(t, conn.Raw(func(v any) error {
		raw := v.(driver.Conn).Raw()
		raw.CommitHook(func() bool { return fault != "rollback" })
		raw.WALHook(func(*sqlite3.Conn, string, int) error {
			if fault == "lost" {
				return sqlite3.IOERR
			}
			return nil
		})
		return nil
	}))
}

func (s settlementModel) follow(t *testing.T, actions ...string) settlementModel {
	t.Helper()
next:
	for _, action := range actions {
		for _, edge := range s.steps() {
			if edge.action == action {
				s = edge.to
				continue next
			}
		}
		t.Fatalf("%q not enabled in %+v", action, s)
	}
	return s
}

func (s settlementModel) compare(t *testing.T, db *sql.DB, p *Pipeline, e Event) {
	t.Helper()
	var intent, fact, balance, quota string
	var receipts int
	faultCheck(t, db.QueryRow(`SELECT
 coalesce((SELECT CASE WHEN terminal_digest=$1 THEN amount_state ELSE 'wrong digest' END FROM request_metering_facts WHERE id=$2),''),
 (SELECT count(*) FROM request_settlements WHERE request_id=$2),
 coalesce((SELECT coalesce(failure_code,'open') FROM request_intents WHERE id=$2),''),
 u.balance_amount,k.quota_used_amount FROM users u JOIN api_keys k ON k.user_id=u.id WHERE k.id=$3`,
		e.frozen[:], e.ID, e.APIKeyID).Scan(&fact, &receipts, &intent, &balance, &quota))
	stats := p.Stats()
	if intent != s.intent || fact != s.fact || receipts != s.receipts ||
		balance != [2]string{"9999999999999999.99999999", "9999999999999999.89999998"}[s.debits] ||
		quota != [2]string{"0", "0.10000001"}[s.quota] ||
		stats.Pending != min(1, s.failures) || stats.Committed != uint64(s.confirmations) || stats.Settled != uint64(s.confirmations*s.receipts) ||
		p.CanDispatch() != (s.failures == 0 && s.phase != "unknown admission") {
		t.Fatalf("model=%+v; SQLite intent=%q fact=%q receipts=%d balance=%s quota=%s stats=%+v dispatchable=%t", s, intent, fact, receipts, balance, quota, stats, p.CanDispatch())
	}
}

func TestSettlementModelSQLite(t *testing.T) {
	ctx := t.Context()
	db, e := modelFixture(t)
	var p Pipeline
	var s settlementModel
	faultCheck(t, p.Admit(ctx, db, true, e))
	s = s.follow(t, "commit admission", "ack admission", "dispatch", "freeze priced")

	commitFault(t, db, "rollback")
	if err := p.Finish(ctx, db, true, e); !errors.Is(err, errCommitUnknown) {
		t.Fatalf("vetoed commit: want errCommitUnknown, got %v", err)
	}
	s = s.follow(t, "roll back Persist")
	s.compare(t, db, &p, e)
	changed := e
	e.Usage = new(*e.Usage)
	changed.Usage.InputTokens++
	faultCheck(t, changed.Meter())
	if err := p.Persist(ctx, db, true, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed pending terminal: want ErrConflict, got %v", err)
	}
	s = s.follow(t, "reject conflict")

	commitFault(t, db, "lost")
	if err := p.retryDue(ctx, db, true, time.Now().Add(time.Hour)); !errors.Is(err, errCommitUnknown) {
		t.Fatalf("lost retry reply: want errCommitUnknown, got %v", err)
	}
	s = s.follow(t, "commit Persist", "lose Persist reply")
	s.compare(t, db, &p, e)

	commitFault(t, db, "")
	faultCheck(t, p.retryDue(ctx, db, true, time.Now().Add(time.Hour)))
	s = s.follow(t, "commit Persist", "ack Persist")
	s.compare(t, db, &p, e)
	faultCheck(t, p.Persist(ctx, db, true, e))
	s.follow(t, "duplicate").compare(t, db, &p, e)
}

func TestSettlementModelOrphan(t *testing.T) {
	ctx := t.Context()
	db, e := modelFixture(t)
	var p, restarted Pipeline
	commitFault(t, db, "lost")
	if err := p.Admit(ctx, db, true, e); !errors.Is(err, errAdmissionUnknown) {
		t.Fatalf("lost admission reply: want errAdmissionUnknown, got %v", err)
	}
	s := settlementModel{}.follow(t, "commit admission", "lose admission reply")
	s.compare(t, db, &p, e)
	commitFault(t, db, "")
	faultCheck(t, restarted.Start(ctx, db, true))
	if err := restarted.Persist(ctx, db, true, e); !errors.Is(err, ErrConflict) {
		t.Fatalf("orphaned intent: want ErrConflict, got %v", err)
	}
	s.follow(t, "crash/Start", "reject conflict").compare(t, db, &restarted, e)
}

func TestSettlementModelMark(t *testing.T) {
	ctx := t.Context()
	db, e := modelFixture(t)
	var p, restarted Pipeline
	faultCheck(t, p.Admit(ctx, db, true, e))
	e.UpstreamModel = strings.Repeat("x", 301)
	faultCheck(t, e.Meter())
	commitFault(t, db, "lost")
	if err := p.Finish(ctx, db, true, e); !errors.Is(err, sqlite3.CONSTRAINT_CHECK) {
		t.Fatalf("overlong model: want check constraint failure, got %v", err)
	}
	s := settlementModel{}.follow(t, "commit admission", "ack admission", "dispatch", "freeze priced",
		"permanent failure", "commit mark", "lose mark reply")
	s.compare(t, db, &p, e)
	commitFault(t, db, "")
	faultCheck(t, p.retryDue(ctx, db, true, time.Now().Add(time.Hour)))
	s = s.follow(t, "commit mark", "ack mark")
	s.compare(t, db, &p, e)
	faultCheck(t, restarted.Start(ctx, db, true))
	s.follow(t, "crash/Start").compare(t, db, &restarted, e)
}
