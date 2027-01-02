package routing

import (
	"cmp"
	"math/big"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
)

type window struct {
	start         time.Time
	count, active int
}
type Identity struct{ ID, Model string }

func (c *Candidate) Identity() Identity { return Identity{c.ID, c.Model} }

type path struct {
	access, base, transport string
	proxy                   [32]byte
	connect                 time.Duration
}

func (c *Candidate) path() path {
	access := c.Access
	if access == "" {
		access = c.ID
	}
	return path{access, c.Base, c.Transport, c.proxyHash, c.Connect}
}
func (c *Candidate) SamePath(other *Candidate) bool { return c.path() == other.path() }

type healthKey struct {
	path
	target               Identity
	provider, credential string
	config               [32]byte
	head, idle           time.Duration
}

func (c *Candidate) keys() [2]healthKey {
	p := c.path()
	return [2]healthKey{{path: p}, {p, c.Identity(), c.Provider, c.Credential, c.executionHash, c.Head, c.Idle}}
}

type healthOwner struct {
	access string
	target Identity
}

func (key healthKey) owner() healthOwner { return healthOwner{key.access, key.target} }

type health struct {
	failures int
	until    time.Time
	probe    *Lease
}
type layer struct {
	rule      string
	priority  int
	signature [32]byte
}
type cursor struct {
	layer
	scope     [32]byte
	stream    bool
	retry     bool
	candidate Identity
}
type State struct {
	mu        sync.Mutex
	admission AdmissionStats
	wsRounds  int
	windows   map[string]*window
	used      map[string]*big.Rat
	usageKeys map[string]*Key
	breakers  map[healthKey]*health
	cooldowns map[block]cooldown
	currents  map[cursor]int64
	active    map[healthKey]bool
	layers    map[layer]bool
	scopes    map[[32]byte]bool
}

func (s *State) Reconcile(snapshot *Snapshot) {
	active := map[healthKey]bool{}
	layers := map[layer]bool{}
	scopes := map[[32]byte]bool{}
	now := time.Now()
	for _, k := range snapshot.keys {
		if k.Expires.IsZero() || now.Before(k.Expires) {
			scopes[k.scope] = true
		}
	}
	for _, r := range snapshot.Routes {
		for priority, signature := range r.signatures {
			layers[layer{r.Rule, priority, signature}] = true
		}
		for _, c := range r.Candidates {
			for _, key := range c.keys() {
				active[key] = true
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active, s.layers, s.scopes = active, layers, scopes
	for id, w := range s.windows {
		if w.active == 0 && now.Sub(w.start) >= time.Minute {
			delete(s.windows, id)
		}
	}
	for idx := range s.currents {
		if !layers[idx.layer] || !scopes[idx.scope] {
			delete(s.currents, idx)
		}
	}
	for k, d := range s.cooldowns {
		if !now.Before(*d.RetryAt) {
			delete(s.cooldowns, k)
		}
	}
	// Disabled routes retain their generation through half-open. For removed
	// routes only an outstanding cooldown survives, until the next sweep after expiry.
	for id, h := range s.breakers {
		if !active[id] && !snapshot.inactive[id.owner()] && !now.Before(h.until) {
			delete(s.breakers, id)
		}
	}
}

type AdmissionStats struct {
	InputBytes, MaxInputBytes                        int64
	RejectedInput                                    uint64
	InFlight, MaxInFlight, Images, MaxImages         int
	RejectedFull, RejectedImages, SkippedProbeRounds uint64
}

type Stats struct {
	AdmissionStats
	TrackedKeys, Requests, TrackedChannels, Cooling, HalfOpen int
}

func (s *State) ActiveRequests() (total, wsRounds int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.admission.InFlight, s.wsRounds
}

func (s *State) Stats(snapshot *Snapshot) Stats {
	channels := make(map[healthKey]struct{})
	ids := map[string]bool{}
	for _, route := range snapshot.Routes {
		for _, candidate := range route.Candidates {
			ids[candidate.ID] = true
			for _, key := range candidate.keys() {
				channels[key] = struct{}{}
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := Stats{AdmissionStats: s.admission, TrackedKeys: len(s.windows), TrackedChannels: len(ids)}
	for _, w := range s.windows {
		if now.Sub(w.start) < time.Minute {
			out.Requests += w.count
		}
	}
	for id, health := range s.breakers {
		if _, ok := channels[id]; !ok && !snapshot.inactive[id.owner()] {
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
	return &State{
		admission: AdmissionStats{MaxInFlight: 128, MaxImages: 2, MaxInputBytes: 256 << 20},
		cooldowns: make(map[block]cooldown), windows: map[string]*window{}, used: map[string]*big.Rat{}, breakers: map[healthKey]*health{}, currents: map[cursor]int64{},
	}
}

func (s *State) SetInputLimit(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admission.MaxInputBytes = n
}

func (s *State) SetAdmissionLimits(requests, images int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admission.MaxInFlight, s.admission.MaxImages = requests, images
}

func (s *State) SkipProbeRound() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admission.InFlight < s.admission.MaxInFlight {
		return false
	}
	s.admission.SkippedProbeRounds++
	return true
}

func (s *State) trackUsage(snapshot *Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if snapshot == nil {
		s.usageKeys = nil
		return
	}
	s.usageKeys = snapshot.keysByID
	for id := range s.used {
		if s.usageKeys[id] == nil {
			delete(s.used, id)
		}
	}
}

func (s *State) Settled(id string, used *big.Rat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.usageKeys != nil && s.usageKeys[id] == nil {
		return
	}
	if old := s.used[id]; old == nil || old.Cmp(used) < 0 {
		s.used[id] = new(big.Rat).Set(used)
	}
}
func (s *State) Admit(k *Key, op string) (func(), string, int) {
	return s.admit(k, op, nil, 0)
}

func (s *State) AdmitInput(k *Key, op string, size int64) (*Input, func(), string, int) {
	in := s.NewInput()
	release, code, after := s.admit(k, op, in, size)
	return in, release, code, after
}

func (s *State) QuotaExhausted(k *Key) bool {
	if k.Quota == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exhausted(k)
}

func (s *State) exhausted(k *Key) bool {
	return k.Quota != nil && (k.Used.Cmp(k.Quota) >= 0 || s.used[k.ID] != nil && s.used[k.ID].Cmp(k.Quota) >= 0)
}

func (s *State) admit(k *Key, op string, input *Input, size int64) (func(), string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exhausted(k) {
		return nil, "insufficient_quota", 0
	}
	w := s.windows[k.ID]
	if w == nil {
		w = &window{}
	}
	now := time.Now()
	start, count := w.start, w.count
	if now.Sub(start) >= time.Minute {
		start, count = now, 0
	}
	if k.RPM > 0 && count >= k.RPM {
		remaining := time.Minute - now.Sub(start)
		return nil, "rate_limit_exceeded", int((remaining + time.Second - 1) / time.Second)
	}
	if k.Concurrent > 0 && w.active >= k.Concurrent {
		w.start, w.count = start, count+1
		return nil, "concurrent_limit_exceeded", 0
	}
	a := &s.admission
	if a.InFlight >= a.MaxInFlight {
		a.RejectedFull++
		return nil, "gateway_busy", 0
	}
	image := op == "images_generation" || op == "images_edit"
	if image && a.Images >= a.MaxImages {
		a.RejectedImages++
		return nil, "gateway_busy", 0
	}
	if input != nil && !input.reserve(size) {
		return nil, "gateway_busy", 0
	}
	s.windows[k.ID] = w
	w.start, w.count = start, count+1
	w.active++
	a.InFlight++
	if op == "responses-ws" {
		s.wsRounds++
	}
	if image {
		a.Images++
	}
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.active--
		a.InFlight--
		if op == "responses-ws" {
			s.wsRounds--
		}
		if image {
			a.Images--
		}
	}), "", 0
}

type Lease struct {
	*Candidate
	Decision                           Decision
	state                              *State
	claims                             [2]*health
	FreshConnection                    bool
	PickReason, HalfOpen, FailureScope string
	CooldownUntil                      *time.Time
}

const (
	network = iota
	execution
)

func (l *Lease) Headers()                       { l.feedback(network, true, nil) }
func (l *Lease) ConnectionFailed(cfg *Settings) { l.feedback(network, false, cfg) }
func (l *Lease) Completed()                     { l.feedback(execution, true, nil) }
func (l *Lease) ExecutionFailed(cfg *Settings)  { l.feedback(execution, false, cfg) }

// A new pointer starts a generation. Leases from before an opening or
// a half-open verdict cannot update the new generation.
func (l *Lease) feedback(dim int, success bool, cfg *Settings) {
	s := l.state
	s.mu.Lock()
	defer s.mu.Unlock()
	key := l.keys()[dim]
	if !success {
		l.FailureScope = dimensions[dim]
	}
	h := l.claims[dim]
	l.claims[dim] = nil
	if h == nil || s.breakers[key] != h {
		return
	}
	if success {
		h.failures = 0
	} else {
		h.failures++
	}
	if h.probe == l || !success && h.failures >= cfg.Health.Threshold {
		next := &health{}
		if !success {
			l.CooldownUntil = &next.until
			next.until = time.Now().Add(time.Duration(cfg.Health.Cooldown) * time.Second)
		}
		s.breakers[key] = next
	}
}
func (l *Lease) Release() {
	s := l.state
	s.mu.Lock()
	defer s.mu.Unlock()
	for dim, h := range l.claims {
		if h != nil && h.probe == l {
			h.probe = nil
		}
		l.claims[dim] = nil
	}
}

func (s *State) Available(route *Route, k *Key, client clientinfo.Client) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, c := range route.Candidates {
		if k.Exclusion(c, client) != "" {
			continue
		}
		if spec, ok := route.targetSpec(c); ok && spec.Allows(c.Auth) && s.decision(c, now, false).allowed(false) {
			return true
		}
	}
	return false
}

var dimensions = [2]string{"path", "execution"}

type Preference struct {
	Channel                    string
	HasSession, RequireChannel bool
	Client                     clientinfo.Client
	Trace                      *SelectionTrace
	Account                    *AccountKey
	Provider, Credential       string
	Candidate                  Identity
	Required                   bool
	Resume                     bool
	Stream                     bool
}

func (r *Route) Providers() *provider.Registry {
	if r.registry != nil {
		return r.registry
	}
	return builtin.Default()
}

func (r *Route) targetSpec(c *Candidate) (provider.OperationSpec, bool) {
	return r.Providers().Operation(c.Provider, cmp.Or(c.TargetOperation, r.Operation))
}

func (p Preference) matches(c *Candidate) bool {
	if p.Candidate != c.Identity() {
		return false
	}
	if p.Account != nil && *p.Account != c.AccountKey() {
		return false
	}
	return p.Provider == "" || p.Provider == c.Provider && p.Credential == c.Credential
}

func (p Preference) permits(route *Route, c *Candidate) bool {
	spec, ok := route.targetSpec(c)
	return ok && spec.Allows(c.Auth) && (p.Stream || spec.Stream != provider.Required) && (!p.Stream || spec.Stream != provider.Forbidden)
}

func (s *State) TransportMismatch(route *Route, k *Key, pref Preference) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range route.Candidates {
		if k.Exclusion(c, pref.Client) != "" {
			continue
		}
		spec, ok := route.targetSpec(c)
		if !pref.Stream && pref.matches(c) && ok && spec.Allows(c.Auth) && spec.Stream == provider.Required && s.decision(c, time.Now(), true).allowed(true) {
			return true
		}
	}
	return false
}

func (s *State) eligible(route *Route, k *Key, exclude map[Identity]string, pref Preference, c *Candidate, now time.Time, trace *SelectionTrace) bool {
	bound := pref.matches(c)
	if reason := k.Exclusion(c, pref.Client); reason != "" {
		trace.Exclude(reason, nil)
		return false
	}
	switch {
	case c.LockSession && !pref.HasSession:
		trace.Exclude("session_required", nil)
		return false
	case pref.RequireChannel && pref.Channel != c.Channel:
		trace.Exclude("session_locked", nil)
		return false
	case !pref.permits(route, c):
		trace.Exclude("protocol", nil)
		return false
	case (pref.Required || pref.Resume) && !bound:
		trace.Exclude("binding", nil)
		return false
	case exclude[c.Identity()] != "":
		trace.Exclude(exclude[c.Identity()], nil)
		return false
	}
	d := s.decision(c, now, bound)
	if !d.allowed(bound) {
		until := d.RetryAt
		if until != nil && !until.After(now) {
			until = nil
		}
		trace.Exclude(cmp.Or(d.exclusion, d.Reason), until)
		return false
	}
	if pref.Resume && s.needsDial(c) {
		trace.Exclude("fresh_connection_required", nil)
		return false
	}
	return true
}

// CanPick checks availability without advancing rotation or reserving a half-open probe.
func (s *State) CanPick(route *Route, k *Key, pref Preference) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.canPick(route, k, nil, pref, time.Now())
}

func (s *State) canPick(route *Route, k *Key, exclude map[Identity]string, pref Preference, now time.Time) bool {
	for _, c := range route.Candidates {
		if s.eligible(route, k, exclude, pref, c, now, nil) {
			return true
		}
	}
	return false
}

func (s *State) Pick(route *Route, k *Key, exclude map[Identity]string, pref Preference) *Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	preferOriginal := false
	if pref.Channel != "" && !pref.RequireChannel {
		original := pref
		original.RequireChannel = true
		preferOriginal = s.canPick(route, k, exclude, original, now)
	}
	eligible := func(c *Candidate, trace *SelectionTrace) bool {
		return (!preferOriginal || c.Channel == pref.Channel) && s.eligible(route, k, exclude, pref, c, now, trace)
	}

	var first, chosen *Candidate
	for _, c := range route.Candidates {
		if first != nil && first.Priority != c.Priority {
			break
		}
		if !eligible(c, pref.Trace) {
			continue
		}
		if first == nil {
			first = c
		}
		if pref.matches(c) {
			chosen = c
			break
		}
	}
	if first == nil {
		return nil
	}
	if chosen == nil {
		tier := layer{route.Rule, first.Priority, route.signatures[first.Priority]}
		currents := s.currents
		if s.layers != nil && (!s.layers[tier] || !s.scopes[k.scope]) {
			currents = make(map[cursor]int64)
		}
		var sum, best int64
		var winner cursor
		for _, c := range route.Candidates {
			if c.Priority > first.Priority {
				break
			}
			if c.Priority != first.Priority || !eligible(c, nil) {
				continue
			}
			sum += int64(c.Weight)
			if c.Strategy == "weighted_round_robin" {
				idx := cursor{tier, k.scope, pref.Stream, len(exclude) > 0, c.Identity()}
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
	lease := &Lease{Candidate: chosen, Decision: s.decision(chosen, now, pref.matches(chosen)), state: s}
	switch {
	case pref.Resume:
		lease.PickReason = "resume"
	case pref.Required:
		lease.PickReason = "strict"
	case pref.matches(chosen):
		lease.PickReason = "affinity"
	case chosen.Strategy == "weighted_round_robin":
		lease.PickReason = chosen.Strategy
	default:
		lease.PickReason = "weighted_random"
	}
	for dim, key := range chosen.keys() {
		h := s.breakers[key]
		if h == nil {
			if s.active != nil && !s.active[key] {
				continue
			}
			h = &health{}
			s.breakers[key] = h
		}
		lease.claims[dim] = h
		if !h.until.IsZero() {
			h.probe = lease
			if lease.HalfOpen != "" {
				lease.HalfOpen = "both"
			} else {
				lease.HalfOpen = dimensions[dim]
			}
			if dim == network {
				lease.FreshConnection = true
			}
		}
	}
	return lease
}

func (s *State) needsDial(c *Candidate) bool {
	h := s.breakers[c.keys()[network]]
	return h != nil && !h.until.IsZero()
}
