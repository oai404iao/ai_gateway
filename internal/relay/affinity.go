package relay

import (
	"container/list"
	"net/http"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/routing"
)

type bindingKey struct {
	key, rule, name       string
	policy, hash, session [32]byte
}
type binding struct {
	subject  *routing.Key
	key      bindingKey
	digest   [32]byte
	ttl      time.Duration
	hit      *cached
	rejected bool
}
type cached struct {
	session   routing.Session
	account   routing.AccountKey
	strict    bool
	candidate routing.Identity
	expires   time.Time
	pos       *list.Element
}

func (v *cached) matches(c *routing.Candidate) bool {
	return v.candidate == c.Identity() && v.account == c.AccountKey()
}

func (req *request) preference() routing.Preference {
	pref := routing.Preference{
		Stream: req.in.Stream, Client: req.in.client.Client, Trace: &req.life.SelectionTrace,
		HasSession: req.real.apiKey != "", Channel: req.bound.channel,
		RequireChannel: req.bound.locked || req.bound.channel != "" && req.in.Previous != "" && req.route.Operation != "responses-ws",
	}
	b := req.session
	if b == nil || b.hit == nil {
		return pref
	}
	v := b.hit
	pref.Candidate, pref.Account, pref.Required = v.candidate, &v.account, v.strict
	return pref
}

type bindings struct {
	view    *routing.Snapshot
	mu      sync.Mutex
	entries map[bindingKey]*cached
	order   list.List
	active  map[[32]byte]bool
	max     int
}

func (b *bindings) remove(key bindingKey) {
	b.order.Remove(b.entries[key].pos)
	delete(b.entries, key)
}

func (b *bindings) reconcile(s *routing.Snapshot) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.view = s
	p := s.Settings.Affinity
	b.active = p.RuleIDs()
	b.max = p.MaxEntries()
	now := time.Now()
	for k, v := range b.entries {
		// A strict hit still constrains selection to its original account after a rebind.
		if !b.active[k.policy] || !now.Before(v.expires) || !s.AcceptsSubject(v.session) || !v.strict && !s.Accepts(v.session) {
			b.remove(k)
		}
	}
	for len(b.entries) > b.max {
		b.remove(b.order.Front().Value.(bindingKey))
	}
}

func (b *bindings) match(s *routing.Snapshot, k *routing.Key, r *routing.Route, h http.Header, body []byte, session [32]byte) *binding {
	m, ok := s.Settings.Affinity.Resolve(r.Operation, r.Model, h, body)
	if !ok {
		return nil
	}
	key := bindingKey{k.ID, r.Rule, m.Name, m.RuleID, m.CacheKey, session}
	b.mu.Lock()
	defer b.mu.Unlock()
	if v := b.entries[key]; v != nil && !time.Now().Before(v.expires) {
		b.remove(key)
	}
	return &binding{subject: k, key: key, digest: m.Digest, ttl: m.TTL, hit: b.entries[key]}
}

func (b *bindings) forget(v *binding) {
	if v == nil || v.hit == nil || v.hit.strict {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries[v.key] == v.hit {
		b.remove(v.key)
	}
	v.hit = nil
}

func (b *bindings) remember(v *binding, candidate *routing.Candidate, strict bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := routing.SessionFor(v.subject, candidate)
	if !b.view.Accepts(session) || !b.active[v.key.policy] || b.max == 0 || b.entries[v.key] != v.hit {
		return
	}
	if b.entries == nil {
		b.entries = make(map[bindingKey]*cached)
	}
	if v.hit != nil {
		b.remove(v.key)
	}
	if len(b.entries) >= b.max {
		b.remove(b.order.Front().Value.(bindingKey))
	}
	b.entries[v.key] = &cached{session: session, strict: strict, candidate: candidate.Identity(), account: candidate.AccountKey(),
		expires: time.Now().Add(v.ttl), pos: b.order.PushBack(v.key)}
}

func (s *Service) Affinity(clear bool, name string) any {
	b := &s.bindings
	b.mu.Lock()
	defer b.mu.Unlock()
	counts := map[string]int{}
	total, cleared := 0, 0
	now := time.Now()
	for k, v := range b.entries {
		if now.After(v.expires) {
			b.remove(k)
			continue
		}
		if clear && (name == "" || k.name == name) {
			b.remove(k)
			cleared++
			continue
		}
		counts[k.name]++
		total++
	}
	p := s.Runtime.Current().Settings.Affinity
	rules := []map[string]any{}
	for _, rule := range p.Names() {
		rules = append(rules, map[string]any{"name": rule, "entries": counts[rule]})
	}
	report := map[string]any{"enabled": len(rules) > 0, "total_entries": total, "max_entries": p.MaxEntries(), "rules": rules}
	if clear {
		return map[string]any{"cleared_entries": cleared, "cache": report}
	}
	return report
}
