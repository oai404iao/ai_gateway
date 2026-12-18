package relay

import (
	"net/http"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/routing"
)

type bindingKey struct {
	key, rule, name string
	hash            [32]byte
}
type binding struct {
	key     bindingKey
	digest  [32]byte
	ttl     time.Duration
	max     int
	channel string
}
type cached struct {
	channel string
	expires time.Time
}
type bindings struct {
	mu      sync.Mutex
	entries map[bindingKey]cached
}

func (b *bindings) match(s *routing.Snapshot, k *routing.Key, r *routing.Route, h http.Header, body []byte) *binding {
	p := s.Settings.Affinity
	m, ok := p.Resolve(r.Operation, r.Model, h, body)
	if !ok {
		return nil
	}

	key := bindingKey{k.ID, r.Rule, m.Name, m.CacheKey}
	b.mu.Lock()
	defer b.mu.Unlock()
	entry := b.entries[key]
	v := &binding{key: key, digest: m.Digest, ttl: m.TTL, max: p.MaxEntries()}
	if time.Now().Before(entry.expires) {
		v.channel = entry.channel
	}
	return v
}
func (b *bindings) remember(v *binding, channel string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = make(map[bindingKey]cached)
	}
	if len(b.entries) >= v.max {
		for key, item := range b.entries {
			if time.Now().After(item.expires) {
				delete(b.entries, key)
			}
		}
		for key := range b.entries {
			if len(b.entries) < v.max {
				break
			}
			delete(b.entries, key)
		}
	}
	b.entries[v.key] = cached{channel, time.Now().Add(v.ttl)}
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
			delete(b.entries, k)
			continue
		}
		if clear && (name == "" || k.name == name) {
			delete(b.entries, k)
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
