package relay

import (
	"cmp"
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
	"unicode"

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
	ProxyLog      *slog.Logger
	MetricsLog    *slog.Logger
	ReportFailure func(string, int, []byte)
	DisableQueue  func() (int, int)
	routed        atomic.Int64
	Diagnostics   *diagnostics.Store
	Runtime       *routing.Runtime
	State         *routing.State
	DB            *sql.DB
	SQLite        bool
	Journal       *journal.Journal
	Ledger        ledger.Pipeline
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
	Ledger                  ledger.Stats
	WakeDepth, WakeCapacity int
}

func (s *Service) requestLogStats() (journal.Stats, ledger.Stats) {
	j, l := s.Journal.Stats(), s.Ledger.Stats()
	l.IngressFailures += j.ReplayFailures
	return j, l
}

func (s *Service) Load() Load {
	l := Load{Routing: s.State.Stats(s.Runtime.Current()), Routed: s.routed.Load(), WebSocket: s.sockets.Stats(), WakeDepth: len(s.wake), WakeCapacity: cap(s.wake)}
	l.Journal, l.Ledger = s.requestLogStats()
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
	if s.ProxyLog == nil {
		s.ProxyLog = slog.New(slog.DiscardHandler)
	}
	if s.MetricsLog == nil {
		s.MetricsLog = slog.New(slog.DiscardHandler)
	}
	s.wake = make(chan struct{}, 1)
	s.State = routing.NewState()
	s.Runtime.SetReconciler(func(snap *routing.Snapshot) { s.State.Reconcile(snap); s.bindings.reconcile(snap) })
	m := http.NewServeMux()
	m.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	m.HandleFunc("GET /v1/models", s.models)
	for path, op := range map[string]string{"/v1/responses": "responses", "/v1/chat/completions": "chat_completion", "/v1/alpha/search": "web_search", "/v1/images/generations": "images_generation", "/v1/images/edits": "images_edit"} {
		m.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) { s.forward(w, r, op) })
	}
	s.sockets = ws.New(ws.Config{Authenticate: func(r *http.Request, upgrade bool) (string, error) {
		snap := s.Runtime.Current()
		k, e := authenticate(snap, r)
		if e != nil {
			return "", e
		}
		if !upgrade {
			return k.ID, nil
		}
		for _, route := range snap.Routes {
			if route.Operation == "responses-ws" && s.State.Available(route, k, s.Connector != nil) {
				return k.ID, nil
			}
		}
		return "", problem("websocket_unavailable")
	}, Prepare: s.websocket, MaxIdle: s.Runtime.Current().Settings.WS.Idle, IdleTimeout: time.Duration(s.Runtime.Current().Settings.WS.TTL) * time.Second, MaxAge: time.Duration(s.Runtime.Current().Settings.WS.Age) * time.Second, MaxMessageBytes: s.Runtime.Current().Settings.Limits.WS})
	m.Handle("GET /v1/responses", s.sockets)
	return compression(m)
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
		e, err := s.Ledger.Ingest(ctx, s.DB, s.SQLite, id, b)
		if err != nil {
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
			if s.MetricsLog.Enabled(ctx, slog.LevelInfo) {
				stats, l := s.requestLogStats()
				s.MetricsLog.Info("request log metrics", "pending_bytes", stats.PendingBytes, "recorded", stats.Recorded, "spooled", stats.Spooled, "append_failures", stats.AppendFailures,
					"ingress_rows_total", l.Ingress, "projected_rows_total", l.Projected, "projection_deferred_total", l.Deferred, "settled_rows_total", l.Settled,
					"ingress_failures_total", l.IngressFailures, "projection_failures_total", l.ProjectionFailures, "settlement_failures_total", l.SettlementFailures)
			}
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
func authenticate(s *routing.Snapshot, r *http.Request) (*routing.Key, *ws.Error) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || token == "" || strings.IndexFunc(token, unicode.IsSpace) >= 0 || len(r.Header.Values("Authorization")) != 1 || !strings.EqualFold(scheme, "bearer") {
		return nil, problem("invalid_api_key")
	}
	k := s.Authenticate(token)
	if k == nil {
		return nil, problem("invalid_api_key")
	}
	if !slices.Contains(k.Permissions, "proxy") {
		switch r.URL.Path {
		case "/v1/models":
			return nil, permissionDenied("This API key cannot list models.")
		case "/v1/responses":
			if r.Method == http.MethodGet {
				return nil, permissionDenied("This API key cannot proxy Responses WebSocket requests.")
			}
		}
		return nil, permissionDenied("This API key cannot proxy requests.")
	}
	return k, nil
}

type request struct {
	capture   *diagnostics.Capture
	key       *routing.Key
	route     *routing.Route
	candidate *routing.Lease
	in        policy.Request
	edit      *body.Multipart
	out       []byte
	ev        ledger.Event
	facts     upstream.Facts
	uncertain bool
	finalized bool
	session   *binding
}

func (s *Service) prepare(snap *routing.Snapshot, key *routing.Key, op string, in policy.Request, headers http.Header, preferred routing.Identity, start time.Time) (*request, *ws.Error) {
	protocol := "non_stream"
	if op == "responses-ws" {
		protocol = "websocket"
	} else if in.Stream {
		protocol = "sse"
	}
	event := ledger.Event{ID: uuid.NewString(), StartedAt: start, APIKeyID: key.ID, UserID: key.User, Operation: op, Protocol: protocol, ClientModel: in.Model, ReasoningEffort: in.ReasoningEffort, Outcome: "failed"}
	accessible := func(operation string) *routing.Route {
		route := snap.Routes[[2]string{operation, in.Model}]
		if route == nil || !slices.ContainsFunc(route.Candidates, key.Permits) {
			return nil
		}
		return route
	}
	route := accessible(op)
	if route == nil && op == "responses-ws" {
		route = accessible("responses")
	}
	supportsTier := op == "responses" || op == "responses-ws" || op == "chat_completion"
	if route == nil {
		if supportsTier {
			event.RequestedServiceTier = billing.EffectiveTier("", cmp.Or(in.Tier, "default"))
		}
		return nil, s.undispatched(event, unknownModel(in.Model))
	}
	event.ModelID, event.ModelRuleID = route.ModelID, route.Rule
	if supportsTier {
		var err error
		event.RequestedServiceTier, err = route.Policy.ValidateTier(in.Tier)
		if err != nil {
			return nil, unsupportedTier(in.Model, in.Tier, route.Policy)
		}
	}
	if op == "responses-ws" {
		if route.Operation != "responses-ws" {
			return nil, s.undispatched(event, problem("websocket_unavailable"))
		}
		if in.Previous != "" && preferred.ID == "" {
			return nil, s.undispatched(event, problem("previous_response_not_found"))
		}
	}
	session := s.bindings.match(snap, key, route, headers, in.Body)
	pref := routing.Preference{Candidate: preferred, Required: preferred.ID != "", Stream: in.Stream}
	if session != nil && session.hit != nil {
		if !pref.Required {
			pref.Candidate = session.hit.candidate
		} else if preferred != session.hit.candidate {
			session = nil
		}
	}
	c := s.State.Pick(route, key, nil, pref)
	if !pref.Required && session != nil && session.hit != nil && (c == nil || c.Identity() != session.hit.candidate) {
		if s.State.TransportMismatch(route, key, pref) {
			session = nil
		} else {
			s.bindings.forget(session)
		}
	}
	if c == nil {
		if op == "responses-ws" {
			if in.Previous != "" {
				return nil, s.undispatched(event, problem("previous_response_not_found"))
			}
			return nil, s.undispatched(event, problem("websocket_unavailable"))
		}
		return nil, s.undispatched(event, problem("no_healthy_channel"))
	}
	intent, _ := json.Marshal(event)
	if err := s.Journal.Admit(event.ID, intent); err != nil {
		c.Release()
		return nil, problem("request_log_unavailable")
	}
	s.ProxyLog.Debug("proxy_request_admitted", "id", event.ID, "operation", op, "protocol", protocol)
	s.routed.Add(1)
	return &request{capture: s.Diagnostics.Begin(snap.Settings.Diagnostics, op), session: session, key: key, route: route, candidate: c, in: in, ev: event}, nil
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
	e.ErrorCode, e.ErrorSummary = q.logError()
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
	if q.capture != nil {
		defer func() {
			requestBody := q.out
			if len(requestBody) == 0 {
				requestBody = q.in.Body
			}
			if err := s.Diagnostics.Record(q.ev, q.capture, requestBody, q.facts); err != nil {
				slog.Warn("diagnostic record failed", "id", q.ev.ID)
			}
			q.capture = nil
		}()
	}
	q.candidate.Release()
	if q.ev.Outcome == "failed" && !q.uncertain && q.candidate.Connector != "codex" {
		switch q.ev.ErrorCode {
		case "previous_response_not_found", "connection_limit_reached", "websocket_connection_limit_reached", "invalid_request", "invalid_interrupt_event", "websocket_message_too_large":
		default:
			s.bindings.forget(q.session)
		}
	}
	if q.uncertain || q.complete() != nil {
		slog.Error("request_log_reconciliation_required", "id", q.ev.ID)
		return
	}
	if q.ev.Outcome == "succeeded" && q.session != nil {
		s.bindings.remember(q.session, q.candidate.Identity())
	}
	s.recordTerminal(q.ev)
}
