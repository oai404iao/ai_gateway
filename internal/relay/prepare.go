package relay

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/sessionmap"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func extractAPIKey(r *http.Request) (string, bool) {
	if authValues := r.Header.Values("Authorization"); len(authValues) > 0 {
		if len(authValues) != 1 {
			return "", false
		}
		scheme, token, ok := strings.Cut(authValues[0], " ")
		if !ok || !strings.EqualFold(scheme, "bearer") {
			return "", false
		}
		return token, true
	}
	if r.URL.Path == "/v1/messages" {
		if values := r.Header.Values("X-Api-Key"); len(values) == 1 {
			return values[0], true
		}
		return "", false
	}
	if strings.HasPrefix(r.URL.Path, "/v1beta/models/") || strings.HasPrefix(r.URL.Path, "/v1/models/") {
		if values := r.Header.Values("X-Goog-Api-Key"); len(values) == 1 {
			return values[0], true
		}
		if keys := r.URL.Query()["key"]; len(keys) == 1 {
			return keys[0], true
		}
	}
	return "", false
}

func stripQueryKey(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil || !q.Has("key") {
		return rawQuery
	}
	q.Del("key")
	return q.Encode()
}

func (s *Service) authenticate(r *http.Request) (*routing.Snapshot, *routing.Key, *ws.Error) {
	snap := s.Runtime.View()
	if s.Runtime.Stopped() {
		return nil, nil, ws.ShuttingDown()
	}
	if snap == nil {
		return nil, nil, problem("configuration_unavailable")
	}
	token, ok := extractAPIKey(r)
	if !ok || token == "" || strings.IndexFunc(token, unicode.IsSpace) >= 0 {
		return nil, nil, problem("invalid_api_key")
	}
	k := snap.Authenticate(token)
	if k == nil {
		return nil, nil, problem("invalid_api_key")
	}
	return snap, k, nil
}

type inbound struct {
	policy.Request
	received         []byte
	profile          continuation.Profile
	client           clientinfo.Info
	headers          http.Header
	declaredTrailers []string
	path, query      string
	edit             *body.Multipart
}

type request struct {
	life    diagnostics.Lifecycle
	key     *routing.Key
	release func()
	route   *routing.Route
	session *binding
	real    sessionKey
	resumed *sessionmap.Handshake
	bound   channelBinding
	window  int64
	in      inbound
	intent  ledger.Event
	phase   phase
}

type attempt struct {
	continuationAttempt
	checked uint64
	*request
	number              int
	timing              upstream.Timing
	prepared, headersAt time.Time
	source              string
	started             time.Time
	candidate           *routing.Lease
	leaveSession        func()
	provider            provider.Provider
	identityMap         *sessionmap.Mapping
	out                 []byte
	upstreamHeaders     http.Header
	capture             *diagnostics.Capture
	facts               upstream.Facts
	drain               upstream.Drain
	stage               transport.State
	committed           bool
	summarized          bool
	sampledResponse     *http.Response
	observedError       bool
	pathFailed          bool
	unavailable         bool
	stopReason          string
	cooldownUntil       *time.Time
	resource            string
	ev                  ledger.Event
}

func (s *Service) prepare(snap *routing.Snapshot, req *request, op string, r *http.Request, preferred ws.Route, start time.Time) (*retryPlan, *ws.Error) {
	key, in := req.key, req.in
	if s.State.QuotaExhausted(key) {
		return nil, problem("insufficient_quota")
	}
	protocol := "non_stream"
	if op == "responses-ws" {
		protocol = "websocket"
	} else if in.Stream {
		protocol = "sse"
	}
	event := ledger.Event{ID: uuid.NewString(), StartedAt: start, APIKeyID: key.ID, UserID: key.User, Operation: op, Protocol: protocol, ClientModel: in.Model, ReasoningEffort: in.ReasoningEffort}
	denied := ""
	accessible := func(operation string) *routing.Route {
		route := snap.Routes[[2]string{operation, in.Model}]
		if route == nil {
			return nil
		}
		for _, c := range route.Candidates {
			if key.Exclusion(c, in.client.Client) == "" {
				return route
			}
		}
		for _, c := range route.Candidates {
			reason := key.Exclusion(c, in.client.Client)
			req.life.Exclude(reason, nil)
			if denied == "" || reason == "client_not_allowed" {
				denied = reason
			}
		}
		return nil
	}
	route := accessible(op)
	if route == nil && op == "responses-ws" {
		route = accessible("responses")
	}
	if route != nil {
		event.ModelID, event.ModelRuleID = route.ModelID, route.Rule
	}
	if op == "responses" || op == "responses-ws" || op == "chat_completion" || op == "anthropic_messages" || op == "gemini_generate_content" {
		if policy := tierPolicy(snap, route, key, in); policy != nil {
			var err error
			event.RequestedServiceTier, err = policy.ValidateTier(in.Tier)
			if err != nil {
				return nil, unsupportedTier(in.Model, in.Tier, *policy)
			}
		} else {
			event.RequestedServiceTier = billing.EffectiveTier("", cmp.Or(in.Tier, "default"))
		}
	}
	s.traceClient(op, in.client.Client)
	if in.client.Invalid {
		return nil, problem("invalid_session_id")
	}
	req.life.ClientKind = string(in.client.Kind)
	if in.client.Conflict {
		req.life.ClientKind = "conflict"
	}
	req.life.SessionSource = cmp.Or(in.client.Source, "none")
	req.life.UpstreamSessionMode = "not_prepared"
	req.life.BindingDecision = "unconfirmed"
	if in.client.SessionID != "" {
		req.real = sessionKey{key.ID, sessionDigest(uuid.MustParse(key.ID), in.client.SessionID)}
	} else if preferred.ID != "" && preferred.ClientModel == in.Model && preferred.SessionDigest != [32]byte{} {
		req.real = sessionKey{key.ID, preferred.SessionDigest}
		req.life.SessionSource = "ws_resume"
	} else {
		req.life.BindingDecision = "no_session"
	}
	bound, e := req.real.read(r.Context(), s.DB)
	if e != nil {
		return nil, s.undispatched(event, req, e)
	}
	req.bound, req.route = bound, route
	if route == nil {
		req.life.RoutingStop = cmp.Or(denied, "no_route")
		failure := unknownModel(in.Model)
		if bound.locked {
			failure = problem("session_channel_unavailable")
		}
		return nil, s.undispatched(event, req, failure)
	}
	req.session = s.bindings.match(snap, key, route, in.headers, in.Body, req.real.digest)
	c, failure := s.selectCandidate(req, op, preferred)
	if failure != nil {
		req.life.RoutingStop = cmp.Or(denied, "no_candidate")
		return nil, s.undispatched(event, req, failure)
	}
	if op == "responses-ws" && in.Previous != "" {
		req.resumed = &preferred.Mapping
	}
	if req.real.apiKey == "" {
		req.window = s.formatWindow(start)
		if op == "responses-ws" && in.Previous != "" {
			req.window = preferred.FormatWindow
		}
	}
	req.life.RoutedMS = elapsed(start, time.Now())
	if s.Runtime.Stopped() {
		c.Release()
		return nil, ws.ShuttingDown()
	}
	req.intent = event
	plan := &retryPlan{service: s, cfg: &snap.Settings}
	if !plan.start(req, c, 1) {
		return nil, s.undispatched(event, req, problem("session_route_busy"))
	}
	admission, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(s.accepting, cancel)
	err := s.Ledger.AdmitWithQuota(admission, s.DB, s.SQLite, event, key.Quota)
	stop()
	cancel()
	if err != nil {
		plan.current.releaseAttempt()
		if s.Runtime.Stopped() {
			return nil, ws.ShuttingDown()
		}
		if errors.Is(err, ledger.ErrQuota) {
			return nil, problem("insufficient_quota")
		}
		slog.Error("accounting_unavailable", "id", event.ID)
		return nil, problem("accounting_unavailable")
	}
	s.ProxyLog.Debug("proxy_request_admitted", "id", event.ID, "operation", op, "protocol", protocol, "plan_generation", snap.Generation)
	s.routed.Add(1)
	req.life.PlanGeneration = snap.Generation
	req.in.path, req.in.query = r.URL.Path, r.URL.RawQuery
	if op == "gemini_generate_content" {
		req.in.query = stripQueryKey(req.in.query)
	}
	return plan, nil
}

func tierPolicy(snap *routing.Snapshot, route *routing.Route, key *routing.Key, in inbound) *billing.Advanced {
	if route != nil {
		return &route.Policy
	}
	for i := range snap.Models {
		m := &snap.Models[i]
		if m.Slug == in.Model {
			if visible, _ := m.Access(key, in.client.Client); visible {
				return &m.Policy
			}
			break
		}
	}
	return nil
}

func (s *Service) selectCandidate(req *request, op string, preferred ws.Route) (*routing.Lease, *ws.Error) {
	route, key := req.route, req.key
	pref := req.preference()
	previous := req.in.Previous != ""
	missing := func() (*routing.Lease, *ws.Error) {
		if req.bound.locked && (route.Operation != op || !s.State.CanPick(route, key, req.preference())) {
			return nil, problem("session_channel_unavailable")
		}
		return nil, problem("previous_response_not_found")
	}
	if op == "responses-ws" && previous {
		target := routing.Identity{ID: preferred.ID, Model: preferred.Model}
		if route.Operation != op || preferred.ID == "" || preferred.ClientModel != req.in.Model || preferred.SessionDigest != req.real.digest || pref.Required && pref.Candidate != target {
			return missing()
		}
		if !pref.Required {
			pref.Account = nil
		}
		pref.Resume = true
		pref.Candidate = target
		pref.Provider, pref.Credential = preferred.Provider, preferred.Credential
	} else if route.Operation != op {
		if req.bound.locked {
			return nil, problem("session_channel_unavailable")
		}
		return nil, problem("websocket_unavailable")
	} else if pref.Candidate.ID != "" && !(pref.Required && pref.HasSession) && s.State.TransportMismatch(route, key, pref) {
		req.session = nil
		pref = req.preference()
	}
	var exclude map[routing.Identity]string
	if op == "responses" && previous {
		// The parent belongs to Responses. Resolve compatibility before reserving the one attempt.
		exclude = make(map[routing.Identity]string)
		for _, c := range route.Candidates {
			if c.TargetOperation != "" && c.TargetOperation != op {
				exclude[c.Identity()] = "protocol"
			}
		}
	}
	if c := s.State.Pick(route, key, exclude, pref); c != nil {
		return c, nil
	}
	if len(exclude) > 0 && s.State.CanPick(route, key, pref) {
		return nil, failure(400, "unsupported_conversion", "/previous_response_id", "A parent response requires a native Responses target.")
	}
	if op != "responses-ws" && !previous && s.streamMismatch(route, key, pref) {
		return nil, failure(400, "unsupported_conversion", "/stream", "No compatible target supports this stream mode.")
	}
	if previous && (op == "responses-ws" || pref.Channel != "") {
		return missing()
	}
	if req.bound.locked {
		return nil, problem("session_channel_unavailable")
	}
	if !pref.HasSession {
		pref.HasSession = true
		if s.State.CanPick(route, key, pref) {
			return nil, problem("session_id_required")
		}
	}
	if op == "responses-ws" {
		return nil, problem("websocket_unavailable")
	}
	return nil, problem("no_healthy_channel")
}
