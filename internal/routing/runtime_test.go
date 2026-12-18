package routing_test

import (
	"context"
	"database/sql"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if key == nil || route == nil || routing.NewState().Pick(route, key, nil, "") == nil || snap.Authenticate("unknown") != nil {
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
	release, reason := state.Admit(key)
	if reason != "" {
		t.Fatal(reason)
	}
	release()
	used := big.NewRat(3, 10)
	state.Settled(key.ID, used)
	used.SetInt64(0)
	state.Settled(key.ID, big.NewRat(1, 10))
	if release, reason = state.Admit(key); release != nil || reason != "insufficient_quota" {
		t.Fatalf("stale settlement reopened quota: %q", reason)
	}
	key.Used = key.Quota
	if _, reason = routing.NewState().Admit(key); reason != "insufficient_quota" {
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
		counts[state.Pick(route, key, nil, "")]++
	}
	if counts[a] != 30 || counts[b] != 10 {
		t.Fatalf("weighted picks a=%d b=%d", counts[a], counts[b])
	}
	if state.Pick(route, &routing.Key{}, nil, "a") != nil || state.Pick(route, key, nil, "b") != b {
		t.Fatal("preferred candidate ignored grant boundaries")
	}
	b.TokenExpiry = time.Now().Add(-time.Hour)
	if state.Pick(route, key, nil, "b") != nil || state.Pick(route, key, map[string]bool{"a": true}, "") != fallback {
		t.Fatal("expired credential remained eligible")
	}
	var cfg routing.Settings
	cfg.Health.Threshold = 2
	cfg.Health.Cooldown = 60
	state.Report(a.ID, false, cfg)
	if state.Pick(route, key, nil, "") != a {
		t.Fatal("early failover")
	}
	state.Report(a.ID, false, cfg)
	if state.Pick(route, key, nil, "") != fallback {
		t.Fatal("failed to leave unhealthy tier")
	}
	state.Report(a.ID, true, cfg)
	if state.Pick(route, key, nil, "") != a {
		t.Fatal("failed to recover")
	}
}
