package routing

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

func SupportsPair(source, target string) bool {
	return source == target || urp.Supported(source, target)
}

func SupportsContinuation(provider, auth, operation string) bool {
	return provider == "codex" && auth == "oauth" && operation == "responses"
}

func (c *Candidate) UpstreamOperation() string {
	return cmp.Or(c.TargetOperation, c.Operation)
}

// ValidateSessionHeader checks the same credential, provider and plan used for dispatch.
func (c *Candidate) ValidateSessionHeader(p provider.Provider) error {
	name := c.UpstreamSessionHeader
	if name == "" {
		return nil
	}
	owner, ok := p.(interface{ ReservesSessionHeader(string) bool })
	if !target.ValidSessionHeader(name) || strings.EqualFold(name, c.Header) ||
		ok && owner.ReservesSessionHeader(name) || c.Plan != nil && c.Plan.UsesRequestHeader(name) {
		return fmt.Errorf("%w: invalid or conflicting upstream_session_header", ErrInvalidConfig)
	}
	return nil
}

// ConfigureExecution resolves the effective transport and execution identity for relay and probe.
func (c *Candidate) ConfigureExecution(cfg *Settings, dial, head, idle sql.NullInt64, rules []string, template, overrides []byte) error {
	base, e := target.NormalizeBase(c.Base)
	if e != nil {
		return e
	}
	c.Base = base
	c.proxyHash = [32]byte{}
	if c.Proxy != nil {
		u, e := url.Parse(base)
		if e != nil {
			return e
		}
		host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		for _, rule := range rules {
			rule = strings.ToLower(strings.TrimSuffix(rule, "."))
			if host == rule || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
				c.Proxy = nil
				break
			}
		}
		if c.Proxy != nil {
			raw, err := json.Marshal(c.Proxy)
			if err != nil {
				return err
			}
			c.proxyHash = sha256.Sum256(raw)
		}
	}

	var documents [2]any
	for i, raw := range [][]byte{template, overrides} {
		if len(raw) == 0 {
			continue
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(&documents[i]); err != nil {
			return err
		}
	}
	fingerprint, err := json.Marshal([]any{[]byte(c.Settings), documents, c.Compression, c.FilterClientMetadata, c.SessionIdentityMappingEnabled, c.UpstreamUserAgent, c.DataHash, c.UpstreamOperation(), c.Auth, c.Header, sha256.Sum256([]byte(c.Secret))})
	if err != nil {
		return err
	}
	c.executionHash = sha256.Sum256(fingerprint)

	connectMS, headMS, idleMS := channelTimeoutsMS(cfg, c.UpstreamOperation(), dial, head, idle)
	c.Connect = time.Duration(connectMS) * time.Millisecond
	c.Head = time.Duration(headMS) * time.Millisecond
	c.Idle = time.Duration(idleMS) * time.Millisecond
	if c.Connect <= 0 || c.Head <= 0 || c.Idle <= 0 {
		return errors.New("invalid channel limits")
	}
	return nil
}

func channelTimeoutsMS(cfg *Settings, operation string, dial, head, idle sql.NullInt64) (int64, int64, int64) {
	h := cfg.Upstream.Head
	switch operation {
	case "web_search":
		h = cfg.Upstream.Search
	case "images_generation", "images_edit":
		h = cfg.Upstream.Images
	}
	timeout := func(v sql.NullInt64, seconds int) int64 {
		if v.Valid {
			return v.Int64
		}
		return int64(seconds) * 1000
	}
	return timeout(dial, cfg.Upstream.Connect), timeout(head, h), timeout(idle, cfg.Upstream.Idle)
}

func (r *Route) compileRotation() {
	slices.SortFunc(r.Candidates, func(a, b *Candidate) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), strings.Compare(a.ID, b.ID), strings.Compare(a.Model, b.Model))
	})
	r.signatures = make(map[int][32]byte)
	type member struct {
		Identity
		ChannelPolicy
		Strategy, Channel, Group, Provider, Auth, Operation, Credential string
		AllowExtraCredits                                               bool
		QuotaThreshold                                                  int
		Stream                                                          provider.StreamPolicy
		Weight                                                          int
	}
	var members []member
	for i, c := range r.Candidates {
		spec, _ := r.targetSpec(c)
		members = append(members, member{
			ChannelPolicy: c.ChannelPolicy,
			Identity:      c.Identity(), Strategy: c.Strategy, Weight: c.Weight,
			Channel: c.Channel, Group: c.Group, Provider: c.Provider, Auth: c.Auth,
			Operation: c.UpstreamOperation(), Stream: spec.Stream, Credential: c.Credential,
			AllowExtraCredits: c.AllowExtraCredits, QuotaThreshold: c.quotaThreshold,
		})
		if i+1 == len(r.Candidates) || r.Candidates[i+1].Priority != c.Priority {
			raw, _ := json.Marshal(members)
			r.signatures[c.Priority] = sha256.Sum256(raw)
			members = members[:0]
		}
	}
}
