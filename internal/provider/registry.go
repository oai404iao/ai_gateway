package provider

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/target"
)

type StreamPolicy string

const (
	Optional  StreamPolicy = "optional"
	Required  StreamPolicy = "required"
	Forbidden StreamPolicy = "forbidden"
)

type RetryPolicy uint8

const (
	NoReplay RetryPolicy = iota
	BeforeCommitOnly
)

type AffinityPolicy uint8

const (
	StrictAffinity AffinityPolicy = iota
	PreferredAffinity
)

type OperationSpec struct {
	Credentials []string
	Anonymous   bool
	Stream      StreamPolicy
	Retry       RetryPolicy
	Affinity    AffinityPolicy
}

func (s OperationSpec) Allows(kind string) bool {
	if kind == "" {
		return s.Anonymous
	}
	return slices.Contains(s.Credentials, kind)
}

type Purpose string

const (
	Import   Purpose = "import"
	Exchange Purpose = "exchange"
	Refresh  Purpose = "refresh"
	Models   Purpose = "models"
	Usage    Purpose = "usage"
	Reset    Purpose = "reset"
)

type Descriptor struct {
	ID, DisplayName string
	Operations      map[string]OperationSpec
	DefaultBase     string
	Targets         map[Purpose]string
}

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func ValidKind(kind string) bool { return kindPattern.MatchString(kind) }

func validBase(base string) bool {
	normal, err := target.NormalizeBase(base)
	if err != nil || normal != strings.TrimRight(base, "/") {
		return false
	}
	u, err := url.Parse(normal)
	return err == nil && !strings.ContainsAny(u.Path, `\%`) && (u.Path == "" || path.Clean(u.Path) == u.Path) && (u.Scheme == "https" || net.ParseIP(u.Hostname()).IsLoopback())
}
func validate(p Provider, d Descriptor) error {
	if !ValidKind(d.ID) || strings.TrimSpace(d.DisplayName) == "" || len(d.Operations) == 0 {
		return fmt.Errorf("invalid descriptor")
	}
	oauth := false
	for op, s := range d.Operations {
		switch op {
		case "responses", "responses-ws", "chat_completion", "web_search", "images_generation", "images_edit", "anthropic_messages", "gemini_generate_content":
		default:
			return fmt.Errorf("unknown operation %q", op)
		}
		if s.Stream != Optional && s.Stream != Required && s.Stream != Forbidden || s.Retry > BeforeCommitOnly || s.Affinity > PreferredAffinity {
			return fmt.Errorf("invalid policy for %s", op)
		}
		if len(s.Credentials) == 0 && !s.Anonymous {
			return fmt.Errorf("missing credentials for %s", op)
		}
		for i, k := range s.Credentials {
			if k != "oauth" && k != "header" && k != "bearer" || slices.Contains(s.Credentials[:i], k) {
				return fmt.Errorf("invalid credentials for %s", op)
			}
			oauth = oauth || k == "oauth"
		}
	}
	_, login := p.(OAuth)
	_, models := p.(ModelDiscovery)
	_, usage := p.(QuotaReader)
	_, reset := p.(QuotaResetter)
	_, imp := p.(CredentialImporter)
	if login != oauth || imp && !login {
		return fmt.Errorf("inconsistent OAuth or import capabilities")
	}
	if (oauth || d.DefaultBase != "") && !validBase(d.DefaultBase) {
		return fmt.Errorf("invalid default base")
	}
	required := map[Purpose]bool{Import: imp, Exchange: login, Refresh: login, Models: models, Usage: usage, Reset: reset}
	for purpose, base := range d.Targets {
		if !required[purpose] || !validBase(base) {
			return fmt.Errorf("invalid %s target", purpose)
		}
	}
	for purpose, needed := range required {
		if needed && d.Targets[purpose] == "" && !(purpose == Models && !oauth) {
			return fmt.Errorf("missing %s target", purpose)
		}
	}
	return nil
}
func (d Descriptor) clone() Descriptor {
	d.Targets = maps.Clone(d.Targets)
	d.Operations = maps.Clone(d.Operations)
	for k, s := range d.Operations {
		s.Credentials = slices.Clone(s.Credentials)
		d.Operations[k] = s
	}
	return d
}

type Registration struct {
	impl Provider
	desc Descriptor
}

func (r Registration) Provider() Provider      { return r.impl }
func (r Registration) Descriptor() Descriptor  { return r.desc.clone() }
func (r Registration) Target(p Purpose) string { return r.desc.Targets[p] }
func (r Registration) Operation(op string) (OperationSpec, bool) {
	s, ok := r.desc.Operations[op]
	s.Credentials = slices.Clone(s.Credentials)
	return s, ok
}

type Registry struct {
	entries map[string]Registration
	ids     []string
}

func NewRegistry(ps ...Definition) (*Registry, error) {
	r := &Registry{entries: make(map[string]Registration)}
	for _, p := range ps {
		if p == nil {
			return nil, fmt.Errorf("nil provider")
		}
		d := p.Descriptor()
		if _, ok := r.entries[d.ID]; ok {
			return nil, fmt.Errorf("duplicate provider %q", d.ID)
		}
		if err := validate(p, d); err != nil {
			return nil, fmt.Errorf("provider %q: %w", d.ID, err)
		}
		r.entries[d.ID] = Registration{impl: p, desc: d.clone()}
		r.ids = append(r.ids, d.ID)
	}
	return r, nil
}
func (r *Registry) Lookup(kind string) (Registration, bool) { p, ok := r.entries[kind]; return p, ok }
func (r *Registry) List() []Descriptor {
	ds := make([]Descriptor, 0, len(r.ids))
	for _, id := range r.ids {
		ds = append(ds, r.entries[id].Descriptor())
	}
	return ds
}
func (r *Registry) Operation(kind, op string) (OperationSpec, bool) {
	return r.entries[kind].Operation(op)
}

type registryKey struct{}

func WithRegistry(ctx context.Context, r *Registry) context.Context {
	return context.WithValue(ctx, registryKey{}, r)
}
func (r *Registry) From(ctx context.Context) *Registry {
	if v, _ := ctx.Value(registryKey{}).(*Registry); v != nil {
		return v
	}
	return r
}
