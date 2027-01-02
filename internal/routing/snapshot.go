package routing

import (
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/transform"
)

type Key struct {
	since            uint64
	lookup, scope    [32]byte
	ID, User         string
	Groups, Channels []string
	Expires          time.Time
	RPM, Concurrent  int
	Quota, Used      *big.Rat
}

func (k *Key) Permits(c *Candidate) bool {
	return slices.Contains(k.Groups, c.Group) || slices.Contains(k.Channels, c.Channel)
}

func (k *Key) Exclusion(c *Candidate, client clientinfo.Client) string {
	if !k.Permits(c) {
		return "unauthorized"
	}
	if !c.AllowedClients.Allows(client.Kind, client.Conflict) {
		return "client_not_allowed"
	}
	return ""
}

type Proxy struct {
	URL      string  `json:"url"`
	Username *string `json:"username,omitempty"`
	Password *string `json:"password,omitempty"`
}

func (p Proxy) canonical() *Proxy {
	if endpoint := proxy.Endpoint(p.URL); endpoint != nil {
		p.URL = endpoint.String()
	}
	return &p
}

type ChannelPolicy struct {
	AllowedClients        clientinfo.Set
	LockSession           bool
	FilterClientMetadata  bool
	UpstreamSessionHeader string
	UpstreamUserAgent     string
}

type Candidate struct {
	ChannelPolicy
	Generation                                                                                                                          uint64
	RefreshGeneration                                                                                                                   int64
	OAuthAccount, OAuthUser                                                                                                             string
	since, bridgeSince                                                                                                                  uint64
	route                                                                                                                               [2]string
	quotaThreshold                                                                                                                      int
	Access                                                                                                                              string
	Disable                                                                                                                             *DisableBinding
	CredentialRevision                                                                                                                  string
	SessionIdentityMappingEnabled                                                                                                       bool
	AllowExtraCredits                                                                                                                   bool
	Operation, TargetOperation, ResponsesContinuation                                                                                   string
	budget                                                                                                                              *budget
	proxyHash, executionHash                                                                                                            [32]byte
	Plan                                                                                                                                *transform.Plan
	Scripts                                                                                                                             []quickjs.Binding
	scriptUnavailable                                                                                                                   bool
	Proxy                                                                                                                               *Proxy
	Settings                                                                                                                            json.RawMessage
	ID, Group, Channel, Credential, Revision, Base, Provider, Transport, Model, Auth, Secret, Header, Multiplier, Compression, Strategy string
	Data                                                                                                                                provider.CredentialData
	DataHash                                                                                                                            [32]byte
	TokenExpiry                                                                                                                         time.Time
	Priority, Weight                                                                                                                    int
	Connect, Head, Idle                                                                                                                 time.Duration
}
type Route struct {
	signatures                                map[int][32]byte
	registry                                  *provider.Registry
	Rule, ModelID, Model, Operation, Currency string
	Price                                     billing.Price
	Effective                                 time.Time
	Policy                                    billing.Advanced
	Candidates                                []*Candidate
}

type Settings = forwarding.Settings

type Snapshot struct {
	targets    map[targetKey]*Candidate
	programs   map[scriptVersion]*quickjs.Program
	Generation uint64
	inactive   map[healthOwner]bool
	Models     []ListedModel
	keys       map[[32]byte]*Key
	keysByID   map[string]*Key
	Routes     map[[2]string]*Route
	Settings   Settings
}

func (s *Snapshot) Authenticate(secret string) *Key {
	k := s.keys[sha256.Sum256([]byte(secret))]
	if k != nil && !k.Expires.IsZero() && !time.Now().Before(k.Expires) {
		return nil
	}
	return k
}

type Runtime struct {
	priceRevision uint64
	gate          sync.Mutex
	stopped       bool
	status        Publication
	switching     *sync.Cond
	once          sync.Once
	builder       chan struct{}
	state         atomic.Pointer[State]
	active        atomic.Pointer[Snapshot]
	reconcile     func(*Snapshot)
	published     func(*Snapshot) func()
}

func (r *Runtime) builders() chan struct{} {
	r.once.Do(func() { r.builder = make(chan struct{}, 1) })
	return r.builder
}

func (r *Runtime) SetReconciler(fn func(*Snapshot)) {
	r.builders() <- struct{}{}
	defer func() { <-r.builder }()
	r.reconcile = fn
	if s := r.Current(); s != nil {
		fn(s)
	}
}

// SetPublished installs the in-memory resource switch. Unlike reconciliation,
// it runs only for committed snapshots, before View and Confirm resume. Return
// any blocking cleanup to run after both publication and builder release.
func (r *Runtime) SetPublished(fn func(*Snapshot) func()) {
	r.builders() <- struct{}{}
	r.published = fn
	var cleanup func()
	if s := r.Current(); s != nil {
		cleanup = fn(s)
	}
	<-r.builder
	if cleanup != nil {
		cleanup()
	}
}

func (r *Runtime) Current() *Snapshot { return r.active.Load() }
func (s *Snapshot) Resolve(original *Key) *Key {
	k := s.keys[original.lookup]
	if k == nil || k.ID != original.ID || k.User != original.User || !k.Expires.IsZero() && !time.Now().Before(k.Expires) {
		return nil
	}
	return k
}
