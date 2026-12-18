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
type health struct {
	failures int
	until    time.Time
}
type State struct {
	mu       sync.Mutex
	windows  map[string]*window
	used     map[string]*big.Rat
	failed   map[string]health
	currents map[string]int64
}

type Stats struct {
	TrackedKeys, Requests, InFlight, TrackedChannels, Cooling int
}

func (s *State) Stats(snapshot *Snapshot) Stats {
	channels := make(map[string]struct{})
	for _, route := range snapshot.Routes {
		for _, candidate := range route.Candidates {
			channels[candidate.ID] = struct{}{}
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
		if _, ok := channels[id]; ok && now.Before(health.until) {
			out.Cooling++
		}
	}
	return out
}

func NewState() *State {
	return &State{windows: map[string]*window{}, used: map[string]*big.Rat{}, failed: map[string]health{}, currents: map[string]int64{}}
}
func (s *State) Settled(id string, used *big.Rat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.used[id]; old == nil || old.Cmp(used) < 0 {
		s.used[id] = new(big.Rat).Set(used)
	}
}
func (s *State) Admit(k *Key) (func(), string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k.Quota != nil && (k.Used.Cmp(k.Quota) >= 0 || s.used[k.ID] != nil && s.used[k.ID].Cmp(k.Quota) >= 0) {
		return nil, "insufficient_quota"
	}
	w := s.windows[k.ID]
	if w == nil {
		w = &window{}
		s.windows[k.ID] = w
	}
	if time.Since(w.start) >= time.Minute {
		w.start = time.Now()
		w.count = 0
	}
	if k.RPM > 0 && w.count >= k.RPM {
		return nil, "rate_limit_exceeded"
	}
	w.count++
	if k.Concurrent > 0 && w.active >= k.Concurrent {
		return nil, "concurrent_limit_exceeded"
	}
	w.active++
	return sync.OnceFunc(func() { s.mu.Lock(); w.active--; s.mu.Unlock() }), ""
}
func (s *State) Report(id string, success bool, cfg Settings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if success {
		delete(s.failed, id)
		return
	}
	x := s.failed[id]
	x.failures++
	if x.failures >= cfg.Health.Threshold {
		x.until = time.Now().Add(time.Duration(cfg.Health.Cooldown) * time.Second)
		x.failures = 0
	}
	s.failed[id] = x
}
func (s *State) Pick(route *Route, k *Key, exclude map[string]bool, preferred string) *Candidate {
	s.mu.Lock()
	defer s.mu.Unlock()
	var chosen *Candidate
	var sum int64
	for _, c := range route.Candidates {
		if !k.Permits(c) || exclude[c.ID] || preferred != "" && preferred != c.ID || time.Now().Before(s.failed[c.ID].until) || !c.TokenExpiry.IsZero() && !c.TokenExpiry.After(time.Now()) {
			continue
		}
		if chosen != nil && chosen.Priority != c.Priority {
			break
		}
		sum += int64(c.Weight)
		if c.Strategy == "weighted_round_robin" {
			s.currents[route.Rule+c.ID] += int64(c.Weight)
			if chosen == nil || s.currents[route.Rule+c.ID] > s.currents[route.Rule+chosen.ID] {
				chosen = c
			}
		} else if rand.Int64N(sum) < int64(c.Weight) {
			chosen = c
		}
	}
	if chosen != nil && chosen.Strategy == "weighted_round_robin" {
		s.currents[route.Rule+chosen.ID] -= sum
	}
	return chosen
}
