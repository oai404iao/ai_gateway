package routing

import (
	"math/big"
	"math/rand/v2"
	"sync"
	"time"
)

type window struct {
	start         time.Time
	count, active int
}
type Identity struct{ ID, Model string }

func (c *Candidate) Identity() Identity { return Identity{c.ID, c.Model} }

type connection struct {
	id, base, revision string
	proxy              [32]byte
	timeout            time.Duration
}

func (c *Candidate) connection() connection {
	return connection{c.ID, c.Base, c.Revision, c.proxyHash, c.Connect}
}

type health struct {
	failures int
	until    time.Time
	probe    *Lease
}
type cursor struct {
	route     *Route
	priority  int
	scope     [32]byte
	stream    bool
	candidate Identity
}
type State struct {
	mu       sync.Mutex
	windows  map[string]*window
	used     map[string]*big.Rat
	failed   map[connection]health
	currents map[cursor]int64
	active   map[connection]bool
	routes   map[*Route]bool
}

func (s *State) Reconcile(snapshot *Snapshot) {
	active := map[connection]bool{}
	routes := map[*Route]bool{}
	for _, r := range snapshot.Routes {
		routes[r] = true
		for _, c := range r.Candidates {
			active[c.connection()] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active, s.routes = active, routes
	clear(s.currents)
	for id := range s.failed {
		if !active[id] {
			delete(s.failed, id)
		}
	}
}

type Stats struct {
	TrackedKeys, Requests, InFlight, TrackedChannels, Cooling, HalfOpen int
}

func (s *State) Stats(snapshot *Snapshot) Stats {
	channels := make(map[connection]struct{})
	for _, route := range snapshot.Routes {
		for _, candidate := range route.Candidates {
			channels[candidate.connection()] = struct{}{}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := Stats{TrackedKeys: len(s.windows), TrackedChannels: len(channels)}
	for _, w := range s.windows {
		if now.Sub(w.start) < time.Minute {
			out.Requests += w.count
		}
		out.InFlight += w.active
	}
	for id, health := range s.failed {
		if _, ok := channels[id]; !ok {
			continue
		}
		if health.probe != nil {
			out.HalfOpen++
		} else if now.Before(health.until) {
			out.Cooling++
		}
	}
	return out
}

func NewState() *State {
	return &State{windows: map[string]*window{}, used: map[string]*big.Rat{}, failed: map[connection]health{}, currents: map[cursor]int64{}}
}
func (s *State) Settled(id string, used *big.Rat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.used[id]; old == nil || old.Cmp(used) < 0 {
		s.used[id] = new(big.Rat).Set(used)
	}
}
func (s *State) Admit(k *Key) (func(), string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k.Quota != nil && (k.Used.Cmp(k.Quota) >= 0 || s.used[k.ID] != nil && s.used[k.ID].Cmp(k.Quota) >= 0) {
		return nil, "insufficient_quota", 0
	}
	w := s.windows[k.ID]
	if w == nil {
		w = &window{}
		s.windows[k.ID] = w
	}
	now := time.Now()
	if now.Sub(w.start) >= time.Minute {
		w.start = now
		w.count = 0
	}
	if k.RPM > 0 && w.count >= k.RPM {
		remaining := time.Minute - now.Sub(w.start)
		return nil, "rate_limit_exceeded", int((remaining + time.Second - 1) / time.Second)
	}
	w.count++
	if k.Concurrent > 0 && w.active >= k.Concurrent {
		return nil, "concurrent_limit_exceeded", 0
	}
	w.active++
	return sync.OnceFunc(func() { s.mu.Lock(); w.active--; s.mu.Unlock() }), "", 0
}

// A lease owns a half-open claim only until headers, connection failure or cancellation.
type Lease struct {
	*Candidate
	state *State
	probe bool
}

func (l *Lease) Headers() {
	s := l.state
	s.mu.Lock()
	defer s.mu.Unlock()
	id := l.connection()
	h := s.failed[id]
	if h.until.IsZero() || h.probe == l {
		delete(s.failed, id)
	}
}

func (l *Lease) ConnectionFailed(cfg *Settings) {
	s := l.state
	s.mu.Lock()
	defer s.mu.Unlock()
	id := l.connection()
	h := s.failed[id]
	if s.active != nil && !s.active[id] || !h.until.IsZero() && h.probe != l {
		return
	}
	h.failures++
	if h.probe == l || h.failures >= cfg.Health.Threshold {
		h.until = time.Now().Add(time.Duration(cfg.Health.Cooldown) * time.Second)
		h.probe = nil
	}
	s.failed[id] = h
}

func (l *Lease) Release() { l.releaseProbe(0) }
func (l *Lease) ProbeFailed(cfg *Settings) {
	l.releaseProbe(time.Duration(cfg.Health.Cooldown) * time.Second)
}
func (l *Lease) releaseProbe(cooldown time.Duration) {
	if !l.probe {
		return
	}
	s := l.state
	s.mu.Lock()
	defer s.mu.Unlock()
	id := l.connection()
	h := s.failed[id]
	if h.probe != l {
		return
	}
	h.probe = nil
	if cooldown > 0 {
		h.until = time.Now().Add(cooldown)
	}
	s.failed[id] = h
}

func (s *State) eligible(c *Candidate, k *Key, now time.Time) bool {
	h := s.failed[c.connection()]
	return k.Permits(c) && h.probe == nil && !now.Before(h.until) && (c.TokenExpiry.IsZero() || c.TokenExpiry.After(now))
}

func (s *State) Available(route *Route, k *Key, allowCodex bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, c := range route.Candidates {
		if (allowCodex || c.Connector != "codex") && s.eligible(c, k, now) {
			return true
		}
	}
	return false
}

type Preference struct {
	Candidate Identity
	Required  bool
	Stream    bool
}

func (p Preference) permits(route *Route, c *Candidate) bool {
	return route.Operation != "responses" || p.Stream || c.Connector != "codex"
}

func (s *State) TransportMismatch(route *Route, k *Key, pref Preference) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range route.Candidates {
		if c.Identity() == pref.Candidate && !pref.permits(route, c) && s.eligible(c, k, time.Now()) {
			return true
		}
	}
	return false
}

func (s *State) Pick(route *Route, k *Key, exclude map[*Candidate]bool, pref Preference) *Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	// The first usable priority wins even when an affinity hit or continuation points elsewhere.
	var first *Candidate
	var chosen *Candidate
	for _, c := range route.Candidates {
		if first != nil && first.Priority != c.Priority {
			break
		}
		if exclude[c] || !pref.permits(route, c) || !s.eligible(c, k, now) {
			continue
		}
		if first == nil {
			first = c
		}
		if pref.Candidate == c.Identity() {
			chosen = c
			break
		}
		if pref.Candidate.ID == "" {
			break
		}
	}
	if first == nil || pref.Required && chosen == nil {
		return nil
	}
	if chosen == nil {
		currents := s.currents
		if s.routes != nil && !s.routes[route] {
			currents = make(map[cursor]int64)
		}
		var sum, best int64
		var winner cursor
		for _, c := range route.Candidates {
			if c.Priority > first.Priority {
				break
			}
			if c.Priority != first.Priority || exclude[c] || !pref.permits(route, c) || !s.eligible(c, k, now) {
				continue
			}
			sum += int64(c.Weight)
			if c.Strategy == "weighted_round_robin" {
				idx := cursor{route, c.Priority, k.scope, pref.Stream, c.Identity()}
				currents[idx] += int64(c.Weight)
				if chosen == nil || currents[idx] > best {
					chosen, best, winner = c, currents[idx], idx
				}
			} else if rand.Int64N(sum) < int64(c.Weight) {
				chosen = c
			}
		}
		if chosen.Strategy == "weighted_round_robin" {
			currents[winner] -= sum
		}
	}
	lease := &Lease{Candidate: chosen, state: s}
	id := chosen.connection()
	h := s.failed[id]
	if !h.until.IsZero() {
		lease.probe = true
		h.probe = lease
		s.failed[id] = h
	}
	return lease
}
