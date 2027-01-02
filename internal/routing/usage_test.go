package routing

import (
	"math/big"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestSettledUsagePublication(t *testing.T) {
	db, dsn := testutil.ParityDB(t, "https://example.test/v1", "chat_completion")
	sqlite := strings.HasPrefix(dsn, "sqlite:")
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	update := func(fields string) {
		t.Helper()
		if _, err := db.Exec(`UPDATE api_keys SET ` + fields + `,updated_at=` + now + ` WHERE name='parity'`); err != nil {
			t.Fatal(err)
		}
	}
	var rt Runtime
	s := rt.State()
	rt.SetReconciler(s.Reconcile)
	reload := func() *Key {
		t.Helper()
		if err := rt.Reload(t.Context(), db, sqlite); err != nil {
			t.Fatal(err)
		}
		return rt.View().Authenticate("local-parity-only")
	}
	key := reload()
	s.Settled(key.ID, big.NewRat(1, 1))
	update(`quota_limit_amount='1'`)
	active := reload()
	s.Settled(key.ID, big.NewRat(1, 2))
	if !s.QuotaExhausted(active) {
		t.Fatal("reload or stale settlement reopened active quota")
	}

	old := rt.View()
	var finish func(ChangeOutcome)
	rt.SetReconciler(func(snap *Snapshot) {
		s.Reconcile(snap)
		if snap != old {
			finish = rt.BeginChange()
		}
	})
	update(`status='disabled'`)
	if err := rt.Reload(t.Context(), db, sqlite); err != ErrPending {
		t.Fatal(err)
	}
	finish(NotCommitted)
	if rt.View() != old || !s.QuotaExhausted(active) {
		t.Fatal("discarded snapshot reopened active quota")
	}

	rt.SetReconciler(s.Reconcile)
	if reload() != nil {
		t.Fatal("disabled key still active")
	}
	rt.SetReconciler(func(snap *Snapshot) {
		s.Reconcile(snap)
		if snap != rt.Current() {
			update(`quota_used_amount='2'`)
			s.Settled(key.ID, big.NewRat(2, 1))
		}
	})
	update(`status='active',quota_limit_amount='2'`)
	if !s.QuotaExhausted(reload()) {
		t.Fatal("reactivation missed settlement after snapshot read")
	}

	rt.SetReconciler(s.Reconcile)
	update(`status='revoked',deleted_by=user_id,deleted_at=` + now)
	if reload() != nil || len(s.used) != 0 {
		t.Errorf("deleted key retained: %v", s.used)
	}
	s.Settled(key.ID, big.NewRat(3, 1))
	if len(s.used) != 0 {
		t.Errorf("late settlement restored deleted key: %v", s.used)
	}
}
