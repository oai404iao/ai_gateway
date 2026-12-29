package routing

import (
	"testing"
	"time"
)

func TestSessionSelection(t *testing.T) {
	_, r, k := rotationSnapshot(100)
	a, b := r.Candidates[0], r.Candidates[1]
	a.Channel, a.LockSession, b.Channel = "A", true, "B"
	s := NewState()
	pick := func(pref Preference, want *Candidate) {
		t.Helper()
		l := s.Pick(r, k, nil, pref)
		if l == nil || l.Candidate != want {
			t.Fatalf("got %v want %s", l, want.ID)
		}
		l.Release()
	}
	pick(Preference{Candidate: a.Identity()}, b)
	if len(s.currents) != 1 {
		t.Fatal("ineligible candidate in weight sum")
	}
	pref := Preference{HasSession: true, Channel: "B", Candidate: a.Identity()}
	pick(pref, b)
	b.Priority = 2
	r.compileRotation()
	pick(pref, b)
	pref.Required = true
	pick(pref, a)
	pref.RequireChannel = true
	if l := s.Pick(r, k, nil, pref); l != nil {
		t.Fatal("strict binding bypassed lock")
	}
	pref.Required = false
	l := s.Pick(r, k, nil, pref)
	var cfg Settings
	cfg.Health.Threshold, cfg.Health.Cooldown = 1, 60
	l.ExecutionFailed(&cfg)
	l.Release()
	if s.Pick(r, k, nil, pref) != nil {
		t.Fatal("cooling channel bypassed lock")
	}
	pref.RequireChannel = false
	pick(pref, a)
}

func TestSessionChannelIsNotAccountEvidence(t *testing.T) {
	_, r, k := rotationSnapshot(1)
	c := r.Candidates[0]
	c.Channel = "original"
	p := Preference{Channel: c.Channel, RequireChannel: true, HasSession: true}
	s := NewState()
	l := s.Pick(r, k, nil, p)
	until := time.Now().Add(time.Hour)
	c.budget = &budget{freshUntil: until, sources: []source{{Decision: Decision{State: "draining", validUntil: until}}}}
	if _, reason := l.Funding(c, k); reason != "no_healthy_channel" {
		t.Fatal(reason)
	}
	l.Release()
	if s.Pick(r, k, nil, p) != nil {
		t.Fatal("channel match admitted a new account to draining")
	}
	account := c.AccountKey()
	p.Candidate, p.Account, p.Required = c.Identity(), &account, true
	l = s.Pick(r, k, nil, p)
	if l == nil {
		t.Fatal("existing account rejected")
	}
	defer l.Release()
	if _, reason := l.Funding(c, k); reason != "" {
		t.Fatal(reason)
	}
	c.Secret = "replacement"
	p.Resume = true
	if s.Pick(r, k, nil, p) != nil {
		t.Fatal("continuation bypassed strict account")
	}
}
