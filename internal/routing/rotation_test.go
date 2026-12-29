package routing

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
)

func rotationSnapshot(weight int) (*Snapshot, *Route, *Key) {
	a := &Candidate{ID: "a", Group: "g", Provider: "general", Model: "m", Weight: weight, Strategy: "weighted_round_robin"}
	b := *a
	b.ID, b.Weight = "b", 1
	route := &Route{Rule: "rule", Operation: "responses", Candidates: []*Candidate{a, &b}}
	route.compileRotation()
	key := &Key{Groups: []string{"g"}}
	return &Snapshot{Routes: map[[2]string]*Route{{"responses", "alias"}: route}, keys: map[[32]byte]*Key{{}: key}}, route, key
}

func TestClientScopeRotation(t *testing.T) {
	snap, r, k := rotationSnapshot(100)
	a, b := r.Candidates[0], r.Candidates[1]
	allowed, err := clientinfo.ParseSet([]byte(`["codex"]`))
	if err != nil {
		t.Fatal(err)
	}
	a.AllowedClients = allowed
	r.compileRotation()
	s := NewState()
	s.Reconcile(snap)
	var trace SelectionTrace
	pref := Preference{Client: clientinfo.Client{Kind: clientinfo.Pi}, Trace: &trace}
	pick := s.Pick(r, k, nil, pref)
	if pick == nil || pick.Candidate != b || trace.Excluded["client_not_allowed"] != 1 {
		t.Fatalf("weighted selection: pick=%v trace=%+v", pick, trace)
	}
	pick.Release()
	if len(s.currents) != 1 || s.breakers[a.keys()[network]] != nil || s.breakers[a.keys()[execution]] != nil {
		t.Fatal("excluded candidate advanced rotation or acquired health state")
	}
	pref.Candidate, pref.Required = a.Identity(), true
	if s.Pick(r, k, nil, pref) != nil {
		t.Fatal("strict affinity overrode the client filter or allowed fallback")
	}
	pref.Client.Kind = clientinfo.Codex
	probe := s.Pick(r, k, nil, pref)
	if probe == nil || probe.Candidate != a {
		t.Fatal("authorized client lost its strict candidate")
	}
	cfg := &snap.Settings
	cfg.Health.Threshold, cfg.Health.Cooldown = 1, 0
	probe.ConnectionFailed(cfg)
	probe.Release()
	pref.Client.Kind, pref.Required = clientinfo.Pi, false
	other := s.Pick(r, k, nil, pref)
	if other == nil || other.Candidate != b || s.Stats(snap).HalfOpen != 0 {
		t.Fatal("soft affinity claimed an unauthorized half-open probe")
	}
	other.Release()
}

func TestRotationActiveScope(t *testing.T) {
	s := NewState()
	pick := func(r *Route, k *Key, want string) {
		t.Helper()
		l := s.Pick(r, k, nil, Preference{})
		if l == nil {
			t.Fatalf("want %s, no candidate", want)
		}
		l.Release()
		if l.ID != want {
			t.Fatalf("want %s, got %s", want, l.ID)
		}
	}
	old, r, k := rotationSnapshot(1)
	s.Reconcile(old)
	pick(r, k, "a")

	shared, route, retired := rotationSnapshot(1)
	retired.Expires = time.Unix(1, 0)
	other := &Key{Groups: []string{"g"}}
	shared.keys[[32]byte{1}] = other
	s.Reconcile(shared)
	pick(route, other, "b")
	pick(route, other, "a")

	expired, _, inactive := rotationSnapshot(1)
	inactive.Expires = time.Unix(1, 0)
	s.Reconcile(expired)
	pick(r, k, "a")
	s.Reconcile(old)
	pick(r, k, "a")
}

func TestRotationReload(t *testing.T) {
	for _, weight := range []int{1, 3} {
		s := NewState()
		counts := map[string]int{}
		for range 10 * (weight + 1) {
			snap, r, k := rotationSnapshot(weight)
			s.Reconcile(snap)
			counts[s.Pick(r, k, nil, Preference{}).ID]++
		}
		if counts["a"] != 10*weight || counts["b"] != 10 {
			t.Errorf("weight %d: %v", weight, counts)
		}
	}
}

func TestRotationRetry(t *testing.T) {
	s := NewState()
	counts := map[string]int{}
	for range 20 {
		snap, r, k := rotationSnapshot(1)
		primary := *r.Candidates[0]
		primary.ID = "primary"
		for _, c := range r.Candidates {
			c.Priority = 1
		}
		r.Candidates = append([]*Candidate{&primary}, r.Candidates...)
		r.compileRotation()
		s.Reconcile(snap)
		first := s.Pick(r, k, nil, Preference{})
		first.Release()
		if first.ID != primary.ID {
			t.Fatal(first.ID)
		}
		retry := s.Pick(r, k, map[Identity]string{first.Identity(): "tried"}, Preference{})
		counts[retry.ID]++
		retry.Release()
	}
	if counts["a"] != 10 || counts["b"] != 10 {
		t.Fatal(counts)
	}
}

func TestRotationReloadStalePicks(t *testing.T) {
	s := NewState()
	old, r, k := rotationSnapshot(1)
	retry := map[Identity]string{r.Candidates[0].Identity(): "tried"}
	s.Reconcile(old)
	s.Pick(r, k, nil, Preference{}).Release()
	s.Pick(r, k, retry, Preference{}).Release()
	changed, next, key := rotationSnapshot(3)
	s.Reconcile(changed)
	s.Pick(r, k, nil, Preference{}).Release()
	s.Pick(r, k, retry, Preference{}).Release()
	if len(s.currents) != 0 {
		t.Fatal("changed weights retained or revived old layer")
	}
	s.Pick(next, key, nil, Preference{}).Release()
	revoked, now, currentKey := rotationSnapshot(3)
	currentKey.scope[0] = 1
	currentKey.Channels = []string{"extra"}
	s.Reconcile(revoked)
	s.Pick(next, key, nil, Preference{}).Release()
	if len(s.currents) != 0 {
		t.Fatal("revoked grant scope retained or revived")
	}
	s.Pick(now, currentKey, nil, Preference{}).Release()
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { s.Pick(now, currentKey, nil, Preference{}).Release() })
	}
	s.Reconcile(&Snapshot{keys: revoked.keys})
	wg.Wait()
	s.Pick(now, currentKey, nil, Preference{}).Release()
	if len(s.currents) != 0 {
		t.Fatal("deleted rule retained or revived")
	}
}

func TestRotationTemporaryExclusions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewState()
		snap, r, k := rotationSnapshot(1)
		a, b := r.Candidates[0], r.Candidates[1]
		b.ID, b.Model = a.ID, "m2"
		r.compileRotation()
		s.Reconcile(snap)
		pick := func(want *Candidate, exclude map[Identity]string, pref Preference) {
			t.Helper()
			l := s.Pick(r, k, exclude, pref)
			if l == nil || l.Candidate != want {
				t.Fatalf("want %v, got %v", want.Identity(), l)
			}
			l.Release()
		}
		pick(a, nil, Preference{})
		pick(a, nil, Preference{Stream: true})
		pick(a, nil, Preference{Candidate: a.Identity()})
		retry := map[Identity]string{{ID: "failed"}: "tried"}
		pick(a, retry, Preference{})
		pick(b, map[Identity]string{a.Identity(): "tried"}, Preference{})
		until := time.Now().Add(time.Minute)
		s.block(b, "model", until, until)
		s.Reconcile(snap)
		pick(a, nil, Preference{})
		pick(a, retry, Preference{})
		time.Sleep(time.Minute)
		pick(b, retry, Preference{})
		pick(b, nil, Preference{})
		pick(a, nil, Preference{})
	})
}
