package routing

import (
	"database/sql"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestRestoreHealth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewState()
		snap, r, k := rotationSnapshot(1)
		s.Reconcile(snap)
		c := r.Candidates[0]
		pick := func() *Lease { return s.Pick(r, k, nil, Preference{Required: true, Candidate: c.Identity()}) }
		cfg := &snap.Settings
		cfg.Health.Threshold, cfg.Health.Cooldown = 1, 30
		l := pick()
		l.ExecutionFailed(cfg)
		l.Release()
		s.block(c, "rate_limit", time.Now().Add(time.Second), time.Time{})
		s.Reconcile(&Snapshot{})
		c.Revision = "restored"
		s.Reconcile(snap)
		c.Head = time.Minute
		if pick() != nil {
			t.Fatal("resource cooldown lost")
		}
		time.Sleep(time.Second)
		changed := pick()
		if changed == nil {
			t.Fatal("new timeout inherited old execution breaker")
		}
		changed.Release()
		c.Head = 0
		if pick() != nil {
			t.Fatal("management revision cleared breaker")
		}
		disabled := &Snapshot{inactive: map[healthOwner]bool{c.keys()[execution].owner(): true}}
		s.Reconcile(disabled)
		time.Sleep(29 * time.Second)
		s.Reconcile(disabled)
		s.Reconcile(snap)
		l = pick()
		if l == nil || l.HalfOpen != "execution" || pick() != nil {
			t.Fatal("expected exclusive half-open")
		}
		l.Release()
		s.Reconcile(&Snapshot{})
		if len(s.breakers) != 0 || len(s.cooldowns) != 0 {
			t.Fatal("expired deleted state retained")
		}
	})
}

func TestTransformHealthIdentity(t *testing.T) {
	var cfg Settings
	cfg.Upstream.Connect, cfg.Upstream.Head, cfg.Upstream.Idle = 5, 60, 60
	key := func(template, override string) healthKey {
		t.Helper()
		c := Candidate{Base: "https://example.invalid", Operation: "responses"}
		var timeout sql.NullInt64
		if err := c.ConfigureExecution(&cfg, timeout, timeout, timeout, nil, []byte(template), []byte(override)); err != nil {
			t.Fatal(err)
		}
		return c.keys()[execution]
	}
	const doc = `{"version":1,"api_format":"open_ai_responses","request_json":[{"op":"add","path":"/input","value":[9007199254740992,1]}]}`
	const reordered = `{ "request_json":[{"value":[9007199254740992,1],"path":"/input","op":"add"}],"api_format":"open_ai_responses","version":1 }`
	base := key(doc, doc)
	if key(reordered, reordered) != base {
		t.Fatal("object order or whitespace changed execution identity")
	}
	if key(strings.Replace(doc, "9007199254740992", "9007199254740993", 1), doc) == base {
		t.Fatal("lost numeric precision in template")
	}
	if key(doc, strings.Replace(doc, "9007199254740992,1", "1,9007199254740992", 1)) == base {
		t.Fatal("lost array order in override")
	}
}
