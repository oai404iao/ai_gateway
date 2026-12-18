package routing_test

import (
	"context"
	"database/sql"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func authority(t *testing.T) *sql.DB {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "authority.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	fixture, err := os.ReadFile("../../e2e/go_parity/seed_sqlite.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for stmt := range strings.SplitSeq(strings.ReplaceAll(string(fixture), ":mock", "'https://model.test/v1'"), ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err = tx.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestAuthorityValidation(t *testing.T) {
	db := authority(t)
	if _, err := db.Exec(`INSERT INTO upstream_credentials(id,name,kind,header_name,secret,allowed_base_urls)
 SELECT ag_md5_uuid('header'),'header','header','X-Api-Key',secret,allowed_base_urls FROM upstream_credentials`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE upstream_channels SET updated_at=ag_now(),credential_id=ag_md5_uuid('header')`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		valid     bool
	}{
		{"canonical scope", `UPDATE upstream_credentials SET allowed_base_urls=json_array('https://MODEL.test:443/v1/')`, true},
		{"different origin", `UPDATE upstream_credentials SET allowed_base_urls=json_array('https://model.test:8443/v1')`, false},
		{"different path", `UPDATE upstream_credentials SET allowed_base_urls=json_array('https://model.test/V1')`, false},
		{"credential header", `UPDATE upstream_credentials SET header_name='X-API-Key' WHERE kind='header'`, true},
		{"forbidden header", `UPDATE upstream_credentials SET header_name='Host' WHERE kind='header'`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.Exec(tc.sql); err != nil {
				t.Fatal(err)
			}
			if err = routing.Validate(t.Context(), tx, true); (err == nil) != tc.valid {
				t.Fatalf("valid=%v, got %v", tc.valid, err)
			}
		})
	}
}

func TestReloadAndCommittedRevocation(t *testing.T) {
	db := authority(t)
	var rt routing.Runtime
	const secret = "local-parity-only"
	reload := func() {
		t.Helper()
		if err := rt.Reload(t.Context(), db, true); err != nil {
			t.Fatal(err)
		}
	}
	reload()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := rt.Reload(cancelled, db, true); err == nil {
		t.Fatal("cancelled reload succeeded")
	}
	snap := rt.Current()
	key := snap.Authenticate(secret)
	route := snap.Routes[[2]string{"responses", "parity-model"}]
	if key == nil || route == nil || routing.NewState().Pick(route, key, nil, routing.Preference{}) == nil || snap.Authenticate("unknown") != nil {
		t.Fatal("failed refresh did not retain valid grants")
	}
	if _, err := db.Exec(`UPDATE api_keys SET updated_at=ag_now(),created_at='2000-01-01T00:00:00.000000Z',expires_at='2001-01-01T00:00:00.000000Z'`); err != nil {
		t.Fatal(err)
	}
	if err := rt.Publish(cancelled, db, true); err == nil {
		t.Fatal("cancelled publish succeeded")
	}
	if snap = rt.Current(); snap.Authenticate(secret) != nil || len(snap.Routes) != 0 {
		t.Fatal("committed change left stale authority live")
	}
	reload()
	if snap = rt.Current(); snap.Authenticate(secret) != nil || len(snap.Routes) == 0 {
		t.Fatal("recovered authority accepted expired key or lost routes")
	}
}

func TestMonotonicQuota(t *testing.T) {
	state := routing.NewState()
	key := &routing.Key{ID: "key", Quota: big.NewRat(3, 10), Used: big.NewRat(1, 10)}
	state.Settled(key.ID, big.NewRat(29999999, 100000000))
	release, reason, _ := state.Admit(key)
	if reason != "" {
		t.Fatal(reason)
	}
	release()
	used := big.NewRat(3, 10)
	state.Settled(key.ID, used)
	used.SetInt64(0)
	state.Settled(key.ID, big.NewRat(1, 10))
	if release, reason, _ = state.Admit(key); release != nil || reason != "insufficient_quota" {
		t.Fatalf("stale settlement reopened quota: %q", reason)
	}
	key.Used = key.Quota
	if _, reason, _ = routing.NewState().Admit(key); reason != "insufficient_quota" {
		t.Fatalf("restart ignored stored quota: %q", reason)
	}
}

func TestBalancedGrantsAndExpiry(t *testing.T) {
	a := &routing.Candidate{ID: "a", Group: "g", Channel: "a1", Weight: 3, Strategy: "weighted_round_robin"}
	b := &routing.Candidate{ID: "b", Group: "b2", Channel: "b1", Weight: 1, Strategy: "weighted_round_robin", TokenExpiry: time.Now().Add(time.Hour)}
	fallback := &routing.Candidate{ID: "fallback", Priority: 1, Group: "g", Weight: 10, Strategy: "weighted_round_robin"}
	route := &routing.Route{Rule: "rule", Candidates: []*routing.Candidate{a, b, fallback}}
	key := &routing.Key{Groups: []string{"g"}, Channels: []string{"b1"}}
	state := routing.NewState()
	counts := map[*routing.Candidate]int{}
	for range 40 {
		counts[state.Pick(route, key, nil, routing.Preference{}).Candidate]++
	}
	if counts[a] != 30 || counts[b] != 10 {
		t.Fatalf("weighted picks a=%d b=%d", counts[a], counts[b])
	}
	preferred := routing.Preference{Candidate: b.Identity(), Required: true}
	if state.Pick(route, &routing.Key{}, nil, preferred) != nil || state.Pick(route, key, nil, preferred).Candidate != b {
		t.Fatal("preferred candidate ignored grant boundaries")
	}
	b.TokenExpiry = time.Now().Add(-time.Hour)
	if state.Pick(route, key, nil, preferred) != nil || state.Pick(route, key, map[*routing.Candidate]bool{a: true}, routing.Preference{}).Candidate != fallback {
		t.Fatal("expired credential remained eligible")
	}
	preferred.Required = false
	if state.Pick(route, key, nil, preferred).Candidate != a {
		t.Fatal("expired affinity blocked active candidate")
	}
	preferred.Candidate = fallback.Identity()
	if state.Pick(route, key, nil, preferred).Candidate != a {
		t.Fatal("affinity overrode active tier")
	}
	preferred.Required = true
	if state.Pick(route, key, nil, preferred) != nil {
		t.Fatal("pinned route bypassed active tier")
	}
}

func TestExclusiveRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := routing.NewState()
		a := &routing.Candidate{ID: "a", Group: "g", Weight: 1}
		r := &routing.Route{Rule: "rule", Candidates: []*routing.Candidate{a}}
		k := &routing.Key{Groups: []string{"g"}}
		snap := &routing.Snapshot{Routes: map[[2]string]*routing.Route{{"responses", "test"}: r}}
		cfg := &snap.Settings
		cfg.Health.Threshold = 2
		cfg.Health.Cooldown = 30
		pick := func() *routing.Lease { return s.Pick(r, k, nil, routing.Preference{}) }
		earlier := pick()
		pick().ConnectionFailed(cfg)
		if !s.Available(r, k, true) {
			t.Fatal("early cooldown")
		}
		pick().ConnectionFailed(cfg)
		if pick() != nil || s.Stats(snap).Cooling != 1 {
			t.Fatal("expected cooldown")
		}
		time.Sleep(30 * time.Second)
		if !s.Available(r, k, true) || !s.Available(r, k, true) {
			t.Fatal("preflight claimed probe")
		}
		var group sync.WaitGroup
		winners := make(chan *routing.Lease, 32)
		for range cap(winners) {
			group.Go(func() {
				if l := pick(); l != nil {
					winners <- l
				}
			})
		}
		group.Wait()
		close(winners)
		if len(winners) != 1 || s.Stats(snap).HalfOpen != 1 || s.Available(r, k, true) {
			t.Fatal("probe not exclusive", len(winners), s.Stats(snap))
		}
		probe := <-winners
		earlier.Headers()
		if pick() != nil {
			t.Fatal("stale result released another lease")
		}
		probe.Release()
		second := pick()
		if second == nil {
			t.Fatal("cancellation reopened cooldown")
		}
		probe.ProbeFailed(cfg)
		if pick() != nil {
			t.Fatal("late release lost probe")
		}
		second.ProbeFailed(cfg)
		if pick() != nil || s.Stats(snap).Cooling != 1 {
			t.Fatal("timeout did not reopen cooldown")
		}
		time.Sleep(30 * time.Second)
		pick().ConnectionFailed(cfg)
		if pick() != nil {
			t.Fatal("failed probe must immediately reopen cooldown")
		}
		time.Sleep(30 * time.Second)
		pick().Headers()
		if pick() == nil || s.Stats(snap).HalfOpen != 0 {
			t.Fatal("successful probe did not recover")
		}
	})
}

func TestWeightedModelsOnSameCapability(t *testing.T) {
	a := &routing.Candidate{ID: "same", Model: "one", Group: "g", Strategy: "weighted_round_robin", Weight: 1}
	b := *a
	b.Model = "two"
	route := &routing.Route{Rule: "rule", Candidates: []*routing.Candidate{a, &b}}
	k := &routing.Key{Groups: []string{"g"}}
	s := routing.NewState()
	counts := map[string]int{}
	for range 20 {
		counts[s.Pick(route, k, nil, routing.Preference{}).Model]++
	}
	if counts["one"] != 10 || counts["two"] != 10 {
		t.Fatalf("weighted split: %v", counts)
	}
}
