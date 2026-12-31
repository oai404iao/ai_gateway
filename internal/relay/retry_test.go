package relay

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func TestRetrySoftAffinity(t *testing.T) {
	t.Parallel()
	primary := &routing.Candidate{Provider: "general", ID: "primary", Group: "g", Weight: 1}
	a := &routing.Candidate{Provider: "general", ID: "a", Group: "g", Priority: 1, Weight: 1, Strategy: "weighted_round_robin"}
	b := *a
	b.ID, b.Group = "b", "backup"
	route := &routing.Route{Operation: "responses", Candidates: []*routing.Candidate{primary, a, &b}}
	fallback := &routing.Route{Operation: route.Operation, Candidates: route.Candidates[1:]}
	key := &routing.Key{Groups: []string{"g", "backup"}}
	svc := &Service{State: routing.NewState(), ProxyLog: slog.New(slog.DiscardHandler)}
	cfg := new(routing.Settings)
	cfg.Retry.Enabled, cfg.Retry.Max, cfg.Retry.Status = true, 1, []int{503}
	freePick := func() string {
		lease := svc.State.Pick(fallback, key, nil, routing.Preference{})
		defer lease.Release()
		return lease.ID
	}
	retry := func(k *routing.Key) string {
		t.Helper()
		q := &request{route: route, key: k, session: &binding{hit: &cached{candidate: b.Identity(), account: b.AccountKey()}}}
		q.intent.Operation, q.in.Body = route.Operation, []byte(`{"model":"m"}`)
		plan := retryPlan{cfg: cfg, service: svc}
		plan.start(q, svc.State.Pick(route, k, nil, routing.Preference{}), 1)
		plan.current.stage, plan.current.ev.UpstreamStatusCode = transport.Responded, 503
		if !plan.next(t.Context()) {
			t.Fatal("primary rejection did not retry")
		}
		defer plan.current.candidate.Release()
		return plan.current.candidate.ID
	}
	if got := freePick(); got != "a" {
		t.Fatalf("first free pick = %s", got)
	}
	if got := retry(key); got != "b" {
		t.Fatalf("retry ignored soft binding: %s", got)
	}
	if got := retry(&routing.Key{Groups: []string{"g"}}); got != "a" {
		t.Fatalf("retry ignored revoked grant: %s", got)
	}
	if got := freePick(); got != "b" {
		t.Fatalf("retry advanced free cursor: %s", got)
	}
}

func TestRetryDispatchMatrix(t *testing.T) {
	t.Parallel()
	const previous = `{"previous_response_id":""}`
	for _, tt := range []struct {
		name, operation string
		stage           transport.State
		status          int
		body            string
		enabled         bool
		stop            string
		spent           int
	}{
		{"prepare disabled", "responses", prepareFailed, 0, `{}`, false, "", 0},
		{"dial disabled", "responses", transport.NotSent, 0, `{}`, false, "disabled", 0},
		{"dial enabled", "responses-ws", transport.NotSent, 0, `{}`, true, "", 1},
		{"handshake", "responses-ws", transport.Responded, 503, `{}`, true, "ws_handshake", 0},
		{"http rejection", "responses", transport.Responded, 503, `{"previous_response_id":null}`, true, "", 1},
		{"before error range", "responses", transport.Responded, 399, `{}`, true, "response_started", 0},
		{"unlisted rejection", "responses", transport.Responded, 400, `{}`, false, "status_not_configured", 0},
		{"prepare upload", "images_edit", prepareFailed, 0, "", false, "", 0},
		{"upload policy first", "images_edit", transport.NotSent, 0, "", false, "provider_policy", 0},
		{"empty body first", "responses", transport.NotSent, 0, "", false, "body_not_replayable", 0},
		{"prepare continuation", "responses", prepareFailed, 0, previous, false, "continuation", 0},
		{"ws continuation", "responses-ws", transport.NotSent, 0, previous, true, "continuation", 0},
		{"disabled before body scan", "responses", transport.NotSent, 0, previous, false, "disabled", 0},
		{"invalid json", "responses", transport.Responded, 503, `{`, true, "continuation", 0},
		{"non responses", "chat_completion", transport.Responded, 503, previous, true, "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := &Service{State: routing.NewState(), ProxyLog: slog.New(slog.DiscardHandler)}
			cfg := new(routing.Settings)
			cfg.Retry.Enabled, cfg.Retry.Max, cfg.Retry.Status = tt.enabled, 1, []int{503}
			route := &routing.Route{Operation: tt.operation, Candidates: []*routing.Candidate{
				{Provider: "general", ID: "a", Group: "g", Weight: 1},
				{Provider: "general", ID: "b", Group: "g", Weight: 1, Priority: 1},
			}}
			req := &request{route: route, key: &routing.Key{Groups: []string{"g"}}}
			req.intent.Operation, req.in.Body = tt.operation, []byte(tt.body)
			plan := retryPlan{cfg: cfg, service: svc}
			plan.start(req, svc.State.Pick(route, req.key, nil, routing.Preference{}), 1)
			first := plan.current
			first.stage, first.ev.UpstreamStatusCode = tt.stage, tt.status
			next := plan.next(t.Context())
			defer plan.current.releaseAttempt()
			switched := plan.current.candidate.ID != first.candidate.ID
			if next != (tt.stop == "") || switched != next || first.stopReason != tt.stop || plan.retries != tt.spent {
				t.Fatalf("next=%t channel=%s stop=%q spent=%d", next, plan.current.candidate.ID, first.stopReason, plan.retries)
			}
			if (plan.lastResponse == first) != (next && tt.stage == transport.Responded) {
				t.Fatal("incorrect fallback response")
			}
		})
	}
}

func TestRetryDispatchBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := new(routing.Settings)
	cfg.Retry.Enabled = true
	cfg.Retry.Max = 1
	cfg.Retry.Status = []int{429, 503}
	svc := &Service{State: routing.NewState(), ProxyLog: slog.New(slog.DiscardHandler)}
	q := &request{route: &routing.Route{Operation: "responses"}, key: &routing.Key{Groups: []string{"g"}}}
	q.intent.Operation = q.route.Operation
	q.in.Body = []byte(`{"model":"m"}`)
	for i, id := range []string{"one", "one", "two", "two", "three", "four"} {
		q.route.Candidates = append(q.route.Candidates, &routing.Candidate{Provider: "general", ID: id, Group: "g", Priority: i, Weight: 1})
	}
	plan := retryPlan{cfg: cfg, service: svc}
	cfg.Health.Threshold = 1
	svc.State.Pick(q.route, q.key, nil, routing.Preference{}).ConnectionFailed(cfg)
	plan.start(q, svc.State.Pick(q.route, q.key, nil, routing.Preference{}), 1)
	snap := &routing.Snapshot{Routes: map[[2]string]*routing.Route{{"responses", "m"}: q.route}}
	if svc.State.Stats(snap).HalfOpen != 1 {
		t.Fatal("expected first attempt to hold probe")
	}
	advance := func(ctx context.Context, stage transport.State) bool {
		plan.current.stage = stage
		return plan.next(ctx)
	}
	stop := func(ctx context.Context, stage transport.State, reason string) {
		t.Helper()
		if advance(ctx, stage) || plan.current.stopReason != reason || plan.retries != 0 || svc.State.Stats(snap).HalfOpen != 1 {
			t.Fatalf("want stop %q with unused budget and held probe, got %q, retries=%d, stats=%+v", reason, plan.current.stopReason, plan.retries, svc.State.Stats(snap))
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	svc.shutdown = cancelled
	plan.current.createStarted = true
	stop(cancelled, transport.Uncertain, "create_started")
	plan.current.createStarted = false
	plan.current.bridge = &ws.BridgeTurn{Rejected: &http.Response{StatusCode: 503}}
	stop(cancelled, transport.Responded, "ws_handshake")
	plan.current.bridge = nil
	stop(cancelled, transport.NotSent, "shutdown")
	svc.shutdown = nil
	stop(cancelled, transport.NotSent, "cancelled")
	stop(ctx, transport.Uncertain, "unknown_dispatch")
	stop(ctx, transport.Responded, "response_started")
	plan.current.ev.UpstreamStatusCode = 429
	plan.current.committed = true
	q.phase = draining
	stop(ctx, transport.Responded, "committed")
	plan.current.committed = false
	stop(ctx, transport.Responded, "draining")
	q.phase = preparing
	q.in.edit = &body.Multipart{}
	stop(ctx, transport.NotSent, "body_not_replayable")
	q.in.edit = nil
	q.session = &binding{hit: &cached{candidate: plan.current.candidate.Identity(), strict: true}}
	q.in.Previous = "resp_old"
	stop(ctx, prepareFailed, "continuation")
	q.in.Previous = ""
	cfg.Retry.Enabled = false
	stop(ctx, prepareFailed, "strict_binding")
	stop(ctx, transport.NotSent, "strict_binding")
	cfg.Retry.Enabled = true
	q.session = nil
	first := plan.current
	first.upstreamHeaders = http.Header{"X-First": {"stale"}}
	first.facts = upstream.Facts{Usage: &upstream.Usage{InputTokens: 90}, ErrorCode: "busy"}
	first.ev.StatusCode, first.ev.ErrorCode = 503, "busy"
	if !advance(ctx, prepareFailed) || plan.current.candidate.ID != "two" {
		t.Fatal("prepare failure blocked fallback")
	}
	second := plan.current
	if second == first || second.request != q || second.number != 2 || second.started.Before(first.started) || first.candidate.ID != "one" || svc.State.Stats(snap).HalfOpen != 0 {
		t.Fatal("attempt was reused or probe was not released")
	}
	if second.upstreamHeaders != nil || second.facts.Usage != nil || second.facts.ErrorCode != "" || second.ev.ErrorCode != "" || second.ev.StatusCode != 0 {
		t.Fatal("retry inherited earlier response")
	}
	if !advance(ctx, transport.NotSent) || plan.current.candidate.ID != "three" {
		t.Fatal("prepare failure consumed budget")
	}
	plan.current.ev.UpstreamStatusCode = 503
	if advance(ctx, transport.Responded) || plan.current.candidate.ID != "three" || plan.current.stopReason != "budget_exhausted" {
		t.Fatal("connection failure did not consume budget")
	}
	if !advance(ctx, prepareFailed) || plan.current.candidate.ID != "four" {
		t.Fatal("prepare failure required extra dispatch slot")
	}
	cfg.Retry.Max = 2
	if advance(ctx, transport.NotSent) || plan.current.stopReason != "no_alternative" || plan.retries != 1 {
		t.Fatal("failed selection spent a retry")
	}
}

func TestWSRetryOwnsPreparedInputAndObserver(t *testing.T) {
	t.Parallel()
	const body = `{"type":"response.create","model":"m"}`
	q := &request{key: &routing.Key{Groups: []string{"g"}}, route: &routing.Route{Operation: "responses-ws"}}
	q.intent.Operation = q.route.Operation
	q.in.Model, q.in.Body, q.in.path = "m", []byte(body), "/v1/responses"
	q.in.headers = http.Header{"X-Test": {"original"}}
	for i, id := range []string{"one", "two"} {
		q.route.Candidates = append(q.route.Candidates, &routing.Candidate{Provider: "general", ID: id, Group: "g", Priority: i, Weight: 1, Model: "m", Base: "http://localhost", Plan: &transform.Plan{}})
	}
	svc := &Service{State: routing.NewState(), ProxyLog: slog.New(slog.DiscardHandler)}
	plan := retryPlan{service: svc, cfg: new(routing.Settings)}
	plan.cfg.Retry.Enabled, plan.cfg.Retry.Max = true, 1
	plan.start(q, svc.State.Pick(q.route, q.key, nil, routing.Preference{}), 1)
	q.in.Tier = "priority"
	if _, err := svc.prepareUpstream(t.Context(), plan.current); err == nil {
		t.Fatal("inconsistent normalized service tier reached provider")
	}
	q.in.Tier = ""
	a, err := svc.prepareWS(t.Context(), &plan)
	if err != nil {
		t.Fatal(err)
	}
	first := plan.current
	first.out[0] = '!'
	a.Header.Set("X-Test", "changed")
	b, denied := a.Retry(ws.ErrConnect)
	if b == nil || denied != nil || plan.current == first || plan.current.number != 2 || b.Route.ID != "two" || a.Observer == b.Observer {
		t.Fatal("dial fallback did not create a fresh attempt")
	}
	a.Observe([]byte(`{}`))
	if first.ev.TTFTMS != nil || plan.current.ev.TTFTMS != nil || b.Header.Get("X-Test") != "original" || string(b.Body) != body || string(q.in.Body) != body {
		t.Fatal("previous attempt mutated retry input or timing")
	}
	b.OnDispatch()
	if next, denied := b.Retry(ws.ErrConnect); next != nil || denied != nil || plan.current.stage != transport.Uncertain {
		t.Fatal("create dispatch reopened dial fallback")
	}
}
