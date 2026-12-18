package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/journal"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

type Service struct {
	ReportFailure func(string, int, []byte)
	DisableQueue  func() (int, int)
	routed        atomic.Int64
	Diagnostics   *diagnostics.Store
	Runtime       *routing.Runtime
	State         *routing.State
	DB            *sql.DB
	SQLite        bool
	Journal       *journal.Journal
	Connector     *connector.Client
	ImageSpool    body.Spool
	ImageDir      string
	ImageMemory   int64
	wake          chan struct{}
	clients       sync.Map
	bindings      bindings
	sockets       *ws.Handler
	settingsMu    sync.Mutex
}

type Load struct {
	Routing                 routing.Stats
	Routed                  int64
	Affinity                int
	WebSocket               ws.Stats
	Journal                 journal.Stats
	WakeDepth, WakeCapacity int
}

func (s *Service) Load() Load {
	l := Load{Routing: s.State.Stats(s.Runtime.Current()), Routed: s.routed.Load(), WebSocket: s.sockets.Stats(), Journal: s.Journal.Stats(), WakeDepth: len(s.wake), WakeCapacity: cap(s.wake)}
	s.bindings.mu.Lock()
	now := time.Now()
	for _, v := range s.bindings.entries {
		if now.Before(v.expires) {
			l.Affinity++
		}
	}
	s.bindings.mu.Unlock()
	return l
}

func (s *Service) Handler() http.Handler {
	s.wake = make(chan struct{}, 1)
	s.State = routing.NewState()
	m := http.NewServeMux()
	m.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	m.HandleFunc("GET /v1/models", s.models)
	for path, op := range map[string]string{"/v1/responses": "responses", "/v1/chat/completions": "chat_completion", "/v1/alpha/search": "web_search", "/v1/images/generations": "images_generation", "/v1/images/edits": "images_edit"} {
		m.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) { s.forward(w, r, op) })
	}
	s.sockets = ws.New(ws.Config{Authenticate: func(r *http.Request) (string, error) {
		k, e := authenticate(s.Runtime.Current(), r)
		if e != nil {
			return "", e
		}
		return k.ID, nil
	}, Prepare: s.websocket, MaxIdle: s.Runtime.Current().Settings.WS.Idle, IdleTimeout: time.Duration(s.Runtime.Current().Settings.WS.TTL) * time.Second, MaxAge: time.Duration(s.Runtime.Current().Settings.WS.Age) * time.Second, MaxMessageBytes: s.Runtime.Current().Settings.Limits.WS})
	m.Handle("GET /v1/responses", s.sockets)
	return m
}
func (s *Service) Close() {
	s.sockets.Close()
	s.clients.Range(func(_, v any) bool { v.(*http.Client).CloseIdleConnections(); return true })
}
func (s *Service) Drain(ctx context.Context) error {
	workers := 8
	if s.SQLite {
		workers = 1
	}
	return s.Journal.ReplayWithWorkers(workers, func(id string, b []byte) error {
		var e ledger.Event
		if json.Unmarshal(b, &e) != nil || e.ID != id {
			return errors.New("invalid terminal event")
		}
		if err := ledger.Persist(ctx, s.DB, s.SQLite, e); err != nil {
			return err
		}
		var amount string
		if err := s.DB.QueryRowContext(ctx, "SELECT cast(quota_used_amount AS text) FROM api_keys WHERE id=$1", e.APIKeyID).Scan(&amount); err != nil {
			return err
		}
		used, ok := new(big.Rat).SetString(amount)
		if !ok {
			return errors.New("invalid settled quota")
		}
		s.State.Settled(e.APIKeyID, used)
		return nil
	})
}
func (s *Service) Publish(ctx context.Context) error {
	if err := s.Runtime.Publish(ctx, s.DB, s.SQLite); err != nil {
		return err
	}
	s.applySettings()
	return nil
}

func (s *Service) applySettings() {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	cfg := s.Runtime.Current().Settings
	if cfg.Limits.WS == 0 {
		return
	}
	s.sockets.UpdateLimits(cfg.WS.Idle, time.Duration(cfg.WS.TTL)*time.Second, time.Duration(cfg.WS.Age)*time.Second, cfg.Limits.WS)
	if s.Diagnostics != nil && s.Diagnostics.SetRetention(cfg.Diagnostics.Days) != nil {
		slog.Warn("diagnostic retention update failed")
	}
}

func (s *Service) Run(ctx context.Context, interval time.Duration) {
	reload := time.NewTicker(interval)
	defer reload.Stop()
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-reload.C:
			if e := s.Runtime.Reload(ctx, s.DB, s.SQLite); e != nil {
				slog.Error("configuration rejected; retaining previous snapshot")
			} else {
				s.applySettings()
			}
			continue
		case <-retry.C:
		case <-s.wake:
		}
		if e := s.Drain(ctx); e != nil && ctx.Err() == nil {
			slog.Error("terminal replay pending", "type", errorType(e))
		}
	}
}
func errorType(err error) string {
	if errors.Is(err, ledger.ErrConflict) {
		return "conflict"
	}
	return "persistence"
}
func problem(status int, code string) *ws.Error {
	return &ws.Error{Status: status, Code: code, Message: strings.ReplaceAll(code, "_", " ")}
}
func reject(w http.ResponseWriter, e *ws.Error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": e.Code, "message": e.Message, "type": "invalid_request_error"}})
}
func authenticate(s *routing.Snapshot, r *http.Request) (*routing.Key, *ws.Error) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || len(r.Header.Values("Authorization")) != 1 || !strings.EqualFold(scheme, "bearer") {
		return nil, problem(401, "invalid_api_key")
	}
	k := s.Authenticate(token)
	if k == nil {
		return nil, problem(401, "invalid_api_key")
	}
	if !slices.Contains(k.Permissions, "proxy") {
		return nil, problem(403, "forbidden")
	}
	return k, nil
}
func (s *Service) models(w http.ResponseWriter, r *http.Request) {
	snap := s.Runtime.Current()
	k, e := authenticate(snap, r)
	if e != nil {
		reject(w, e)
		return
	}
	if !slices.Contains(k.Permissions, "models.read") {
		reject(w, problem(403, "forbidden"))
		return
	}
	var ids []string
	for _, v := range snap.Routes {
		if slices.ContainsFunc(v.Candidates, k.Permits) {
			ids = append(ids, v.Model)
		}
	}
	slices.Sort(ids)
	models := []map[string]string{}
	for _, id := range slices.Compact(ids) {
		models = append(models, map[string]string{"object": "model", "id": id, "owned_by": "ai-gateway"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": models})
}

type request struct {
	key       *routing.Key
	route     *routing.Route
	candidate *routing.Candidate
	in        policy.Request
	edit      *body.Multipart
	out       []byte
	ev        ledger.Event
	facts     upstream.Facts
	uncertain bool
	finalized bool
	session   *binding
}

func (s *Service) prepare(snap *routing.Snapshot, key *routing.Key, op string, in policy.Request, headers http.Header, preferred string, start time.Time) (*request, *ws.Error) {
	route := snap.Routes[[2]string{op, in.Model}]
	if route == nil || !slices.ContainsFunc(route.Candidates, key.Permits) {
		return nil, problem(404, "model_not_found")
	}
	tier := ""
	if op == "responses" || op == "chat_completion" || op == "responses-ws" {
		var err error
		tier, err = route.Policy.ValidateTier(in.Tier)
		if err != nil {
			return nil, problem(400, "unsupported_service_tier")
		}
	}
	session := s.bindings.match(snap, key, route, headers, in.Body)
	if preferred == "" && session != nil {
		preferred = session.channel
	}
	c := s.State.Pick(route, key, nil, preferred)
	if c == nil && session != nil && preferred == session.channel && op != "responses-ws" {
		c = s.State.Pick(route, key, nil, "")
	}
	if c == nil {
		return nil, problem(503, "no_available_channel")
	}
	protocol := "non_stream"
	if op == "responses-ws" {
		protocol = "websocket"
	} else if in.Stream {
		protocol = "sse"
	}
	event := ledger.Event{ID: uuid.NewString(), StartedAt: start, APIKeyID: key.ID, UserID: key.User, Operation: op, Protocol: protocol, ClientModel: in.Model, ModelID: route.ModelID, ModelRuleID: route.Rule, RequestedServiceTier: tier, ReasoningEffort: in.ReasoningEffort, Outcome: "failed"}
	intent, _ := json.Marshal(event)
	if err := s.Journal.Admit(event.ID, intent); err != nil {
		return nil, problem(503, "request_log_unavailable")
	}
	s.routed.Add(1)
	return &request{session: session, key: key, route: route, candidate: c, in: in, ev: event}, nil
}
func (q *request) complete() error {
	e := &q.ev
	c := q.candidate
	r := q.route
	e.UpstreamModel = c.Model
	e.ChannelGroupID = c.Group
	e.ChannelID = c.ID
	e.UpstreamCredentialID = c.Credential
	e.CompletedAt = time.Now().UTC()
	e.TotalDurationMS = int(e.CompletedAt.Sub(e.StartedAt).Milliseconds())
	e.ResponseModel = q.facts.Model
	e.ServiceTier = billing.EffectiveTier(q.facts.ServiceTier, e.RequestedServiceTier)
	var u *billing.Usage
	var input int64
	if f := q.facts.Usage; f != nil && !q.facts.UsageInvalid {
		input = f.InputTokens
		u = &billing.Usage{Input: input, Cached: f.CachedInputTokens, CacheWrite: f.CacheWriteTokens, Output: f.OutputTokens, Reasoning: f.ReasoningTokens}
		e.Usage = &ledger.Usage{InputTokens: input, CachedInputTokens: u.Cached, CacheWriteTokens: u.CacheWrite, OutputTokens: u.Output, ReasoningTokens: u.Reasoning}
	}
	out := q.out
	if len(out) == 0 {
		out = []byte(`{}`)
	}
	p, peak, err := r.Policy.Effective(r.Price, input, e.StartedAt, out, e.ServiceTier, c.Multiplier)
	if err != nil {
		return err
	}
	e.PeakPricing = peak
	e.Price = &ledger.Price{Currency: r.Currency, UnitTokens: p.Unit, EffectiveAt: r.Effective, InputUnitPrice: p.Input, CachedInputUnitPrice: p.Cached, CacheWriteUnitPrice: p.CacheWrite, OutputUnitPrice: p.Output}
	charge, err := billing.Charge(p, u, e.Outcome)
	if err != nil {
		return err
	}
	if charge != nil {
		e.CostAmount = *charge
	}
	return nil
}
func (s *Service) finish(q *request) {
	if q.finalized {
		return
	}
	q.finalized = true
	s.routed.Add(-1)
	if q.uncertain || q.complete() != nil {
		slog.Error("request_log_reconciliation_required", "id", q.ev.ID)
		return
	}
	if q.ev.Outcome == "succeeded" && q.session != nil {
		s.bindings.remember(q.session, q.candidate.ID)
	}
	payload, err := json.Marshal(q.ev)
	if err != nil || s.Journal.Finish(q.ev.ID, payload) != nil {
		slog.Error("request_log_reconciliation_required", "id", q.ev.ID)
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	if s.Diagnostics != nil && q.ev.Outcome != "succeeded" {
		d := s.Runtime.Current().Settings.Diagnostics
		if d.Capture && !(d.SkipImages && strings.HasPrefix(q.ev.Operation, "images_")) {
			if s.Diagnostics.Record(q.ev) != nil {
				slog.Warn("diagnostic record failed", "id", q.ev.ID)
			}
		}
	}
}
