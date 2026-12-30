package probe

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/metering"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/sessionheader"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func (w *Worker) round(ctx, active context.Context, cfg schedule) {
	if !cfg.Enabled() || cfg != w.activeSchedule() || w.rt.State().SkipProbeRound() {
		return
	}
	rows, err := w.db.QueryContext(ctx, `SELECT id FROM channel_capabilities WHERE test_model IS NOT NULL AND enabled AND deleted_at IS NULL AND (auto_disabled OR $1) ORDER BY id`, cfg.Mode == "global")
	if err != nil {
		slog.Warn("probe selection failed")
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			slog.Warn("invalid probe target")
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	if rows.Err() != nil || len(ids) == 0 {
		return
	}
	if w.pipeline == nil || w.identity(ctx) != nil {
		slog.Warn("scheduled probe pipeline or system identity unavailable")
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		latest, err := settings(w.db.QueryRowContext(ctx, policySQL))
		if err != nil || latest.Test != cfg || w.rt.State().SkipProbeRound() {
			return
		}
		if err = w.probe(ctx, active, id, cfg); err != nil && ctx.Err() == nil {
			slog.Warn("scheduled probe skipped or failed", "capability", id)
		}
	}
}

var unsafeTarget = errors.New("unsafe scheduled test target")

type attempt struct {
	body                  io.Closer
	lease                 routing.Lease
	headers               http.Header
	streamRequired        bool
	provider              provider.Provider
	event                 ledger.Event
	model, op, multiplier string
	schedule              schedule
	disabled              bool
	price                 billing.Price
	effective             time.Time
	policy                billing.Advanced
	payload               []byte
	dispatch              func(context.Context) (*http.Response, error)
	connect, head, idle   time.Duration
}

func (w *Worker) prepare(ctx context.Context, id string, cfg schedule) (*attempt, error) {
	before := w.rt.Status()
	if !before.Available || !cfg.Enabled() || cfg != w.activeSchedule() {
		return nil, unsafeTarget
	}
	opts := &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	if w.sqlite {
		opts = nil
	}
	tx, err := w.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := settings(tx.QueryRowContext(ctx, policySQL))
	if err != nil {
		return nil, err
	}
	if cfg != current.Test {
		return nil, unsafeTarget
	}
	bindings, err := routing.DisableBindings(ctx, tx, w.sqlite, &current, id)
	if err != nil {
		return nil, err
	}
	binding := bindings[id]
	if binding == nil {
		return nil, unsafeTarget
	}
	sessionHeader := binding.Version.UpstreamSessionHeader
	if sessionHeader.Valid && sessionHeader.String == "" {
		return nil, unsafeTarget
	}
	binding.Version.ForProbe(cfg, binding.TestModel, binding.PricingModel)
	a := &attempt{schedule: cfg}
	e := &a.event
	var base, kind, header, secret, compression string
	var scope, template, override, policy []byte
	var effective any
	var connect, head, idle sql.NullInt64
	var source, wire, revision, account, user string
	var generation int64
	var allow bool
	var threshold int
	var proxied bool
	var settings, bypass, rawData []byte
	var via routing.Proxy
	hosts, now := "to_json(p.no_proxy_hosts)", "now()"
	if w.sqlite {
		hosts, now = "p.no_proxy_hosts", "ag_now()"
	}
	err = tx.QueryRowContext(ctx, `SELECT c.test_model,c.operation,c.auto_disabled,c.request_compression,CAST(c.billing_multiplier AS TEXT),c.override_document,t.document,
 g.id,a.base_url,coalesce(CAST(k.id AS TEXT),''),coalesce(k.kind,''),coalesce(k.header_name,''),coalesce(o.access_token,k.secret,''),k.allowed_base_urls,
 a.provider_kind,a.transport_kind,o.provider_data,ps.settings_value,coalesce(o.account_id,''),coalesce(o.user_id,''),coalesce(o.refresh_generation,0),
 p.id IS NOT NULL,coalesce(p.proxy_url,''),p.username,p.password,`+hosts+`,
 a.connect_timeout_ms,a.response_header_timeout_ms,a.stream_idle_timeout_ms,m.id,m.price_unit_tokens,m.billing_mode,CAST(m.flat_unit_price AS TEXT),CAST(m.input_unit_price AS TEXT),CAST(m.cached_input_unit_price AS TEXT),CAST(m.cache_write_unit_price AS TEXT),CAST(m.output_unit_price AS TEXT),m.price_effective_at,m.advanced_billing,ch.allow_extra_credits,coalesce(k.quota_threshold_percent,0),coalesce(cast(k.revision as text),'')
 FROM channel_capabilities c JOIN upstream_channels ch ON ch.id=c.channel_id JOIN routing_groups g ON g.id=ch.group_id JOIN upstream_accesses a ON a.id=ch.access_id JOIN models m ON m.id=c.test_pricing_model_id
 JOIN channel_identity_registry ci ON ci.id=c.id AND ci.capability_id=c.id JOIN group_identity_registry gi ON gi.id=g.id
 LEFT JOIN config_templates t ON t.id=c.config_template_id AND t.enabled LEFT JOIN upstream_credentials k ON k.id=ch.credential_id AND k.provider_kind=a.provider_kind AND k.enabled AND k.deleted_at IS NULL
 LEFT JOIN proxies p ON p.id=k.proxy_id AND p.enabled
 LEFT JOIN oauth_credentials o ON o.credential_id=k.id AND k.kind='oauth' AND o.provider_kind=a.provider_kind
  AND NOT o.reauth_required AND o.deleted_at IS NULL AND o.refresh_state='idle' AND (o.access_token_expires_at IS NULL OR o.access_token_expires_at>`+now+`)
 LEFT JOIN provider_settings ps ON ps.provider_kind=a.provider_kind AND ps.schema_version=1
 WHERE c.id=$1 AND c.enabled AND c.deleted_at IS NULL AND c.test_model IS NOT NULL AND ch.enabled AND ch.deleted_at IS NULL AND g.enabled AND g.deleted_at IS NULL AND a.enabled AND a.deleted_at IS NULL
  AND (k.id IS NULL OR k.kind!='oauth' OR o.credential_id IS NOT NULL) AND (k.proxy_id IS NULL OR p.id IS NOT NULL)
  AND (ch.credential_id IS NULL OR k.id IS NOT NULL) AND (c.config_template_id IS NULL OR t.id IS NOT NULL) AND m.enabled AND m.deleted_at IS NULL AND m.currency='USD'`, id).Scan(
		&a.model, &a.op, &a.disabled, &compression, &a.multiplier, &override, &template,
		&e.ChannelGroupID, &base, &e.UpstreamCredentialID, &kind, &header, &secret, &scope,
		&source, &wire, &rawData, &settings, &account, &user, &generation, &proxied, &via.URL, &via.Username, &via.Password, &bypass,
		&connect, &head, &idle, &e.ModelID, &a.price.Unit, &a.price.Mode, &a.price.FlatUnitPrice, &a.price.Input, &a.price.Cached,
		&a.price.CacheWrite, &a.price.Output, &effective, &policy, &allow, &threshold, &revision,
	)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if cfg.Mode == "failure_only" && !a.disabled {
		return nil, unsafeTarget
	}
	switch x := effective.(type) {
	case time.Time:
		a.effective = x
	case string:
		a.effective, err = time.Parse(time.RFC3339Nano, x)
	}
	if err != nil || a.effective.IsZero() {
		return nil, unsafeTarget
	}
	a.policy, err = billing.ParseAdvanced(policy)
	if err != nil || a.policy.ValidatePrice(a.price, a.multiplier) != nil {
		return nil, unsafeTarget
	}
	c := &routing.Candidate{
		ChannelPolicy: routing.ChannelPolicy{
			UpstreamSessionHeader: sessionHeader.String,
			UpstreamUserAgent:     binding.Version.UpstreamUserAgent,
			FilterClientMetadata:  binding.Version.FilterClientMetadata,
		},
		ID: id, Channel: binding.Version.Channel, Disable: binding, TokenExpiry: binding.TokenExpiry, Revision: binding.Version.Revision,
		Credential: e.UpstreamCredentialID, Auth: kind, Header: header, Secret: secret, CredentialRevision: revision, OAuthAccount: account, OAuthUser: user, RefreshGeneration: generation,
		Operation: a.op, Model: a.model, AllowExtraCredits: allow, Access: binding.Version.Access,
		Base: base, Transport: wire, Provider: source, Settings: settings, Compression: compression,
	}
	var rules []string
	var endpoint *url.URL
	if proxied {
		endpoint = proxy.WithCredentials(proxy.Endpoint(via.URL), via.Username, via.Password)
		if endpoint == nil || json.Unmarshal(bypass, &rules) != nil {
			return nil, unsafeTarget
		}
		c.Proxy = &via
	}
	if kind == "oauth" {
		c.DataHash = sha256.Sum256(rawData)
	}
	if err = c.ConfigureExecution(&current, connect, head, idle, rules, template, override); err != nil {
		return nil, unsafeTarget
	}
	base = c.Base
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return nil, unsafeTarget
	}
	if c.Proxy == nil {
		endpoint = nil
	} else if u.Scheme == "http" && !net.ParseIP(endpoint.Hostname()).IsLoopback() {
		return nil, unsafeTarget
	}
	if kind != "" {
		var allowed []string
		if secret == "" || strings.ContainsAny(secret, "\r\n") || json.Unmarshal(scope, &allowed) != nil || !slices.ContainsFunc(allowed, func(x string) bool { v, err := target.NormalizeBase(x); return err == nil && v == base }) {
			return nil, unsafeTarget
		}
	}
	a.connect, a.head, a.idle = c.Connect, c.Head, c.Idle
	registry := builtin.From(ctx)
	spec, ok := registry.Operation(source, a.op)
	if !ok || !spec.Allows(kind) || kind == "header" && !target.ValidHeader(header) {
		return nil, unsafeTarget
	}
	entry, _ := registry.Lookup(source)
	p := entry.Provider()
	var data provider.CredentialData
	if kind == "oauth" {
		data, err = provider.ParseCredentialData(p, rawData)
		if err != nil {
			return nil, unsafeTarget
		}
	}
	a.provider = p
	a.streamRequired = spec.Stream == provider.Required
	path, format := "/v1/responses", "open_ai_responses"
	prompt := strings.TrimSpace(cfg.Prompt)
	body := map[string]any{"model": a.model, "stream": a.streamRequired}
	probeHeaders := http.Header{"Content-Type": {"application/json"}}
	switch a.op {
	case "responses":
		body["input"] = prompt
	case "chat_completion":
		path, format = "/v1/chat/completions", "open_ai_chat_completions"
		body["messages"] = []map[string]string{{"role": "user", "content": prompt}}
	case "anthropic_messages":
		path, format = "/v1/messages", "anthropic_messages"
		body["max_tokens"] = 16
		body["messages"] = []map[string]string{{"role": "user", "content": prompt}}
		probeHeaders.Set("Anthropic-Version", "2023-06-01")
	case "gemini_generate_content":
		path, format = "/v1beta/models/"+a.model+":generateContent", "gemini_generate_content"
		body = map[string]any{"contents": []map[string]any{{"role": "user", "parts": []map[string]string{{"text": prompt}}}}}
	default:
		return nil, unsafeTarget
	}
	plan, err := transform.Compile(format, a.op, template, override)
	if err != nil {
		return nil, err
	}
	c.Plan = plan
	raw, _ := json.Marshal(body)
	e.ID = uuid.NewString()
	probe := sessionheader.Scope{ProbeID: e.ID}
	in := provider.Input{
		ID: e.ID, Operation: a.op, Base: base, Path: path, Credential: provider.Credential{ID: e.UpstreamCredentialID, Kind: kind, Header: header, Token: secret, Data: data},
		Compression: compression, Settings: settings, Body: raw, Headers: probeHeaders, Stream: a.streamRequired,
		FilterClientMetadata: c.FilterClientMetadata,
	}
	if provider.UsesSessionSeed(p, in.Client) {
		in.SessionSeed = new(probe.Seed(uuid.MustParse(c.Channel)))
	}
	if err = in.Transform(p, plan, c.UpstreamUserAgent); err != nil {
		return nil, err
	}
	a.payload = in.Body
	var parsed struct {
		Model      string
		Stream     bool
		Tier       string `json:"service_tier"`
		GeminiTier string `json:"serviceTier"`
	}
	if json.Unmarshal(a.payload, &parsed) != nil || (a.op != "gemini_generate_content" && (parsed.Model != a.model || parsed.Stream != a.streamRequired)) {
		return nil, unsafeTarget
	}
	if parsed.Tier == "" && a.op == "gemini_generate_content" {
		parsed.Tier = parsed.GeminiTier
	}
	tier := parsed.Tier
	if tier == "" {
		tier = in.Headers.Get("openai-service-tier")
	}
	e.RequestedServiceTier, err = a.policy.ValidateTier(tier)
	if err != nil {
		return nil, err
	}
	e.Source = "scheduled_test"
	e.Format = format
	e.Operation = a.op
	e.Protocol = "non_stream"
	e.ClientModel = a.model
	e.UpstreamModel = a.model
	e.ChannelID = id
	e.APIKeyID = keyID
	e.UserID = userID
	e.Outcome = "failed"
	e.StartedAt = time.Now().UTC()
	if compression != "default" && compression != "zstd" {
		return nil, unsafeTarget
	}
	var record quota.Record
	if e.UpstreamCredentialID != "" {
		record, err = quota.Get(ctx, w.db, e.UpstreamCredentialID, time.Now())
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil && record.Revision != revision {
			return nil, unsafeTarget
		}
	}
	a.lease.Candidate = c
	a.lease.Decision = w.rt.ProbeDecision(a.lease.Candidate, p, record.Snapshot, record.FreshUntil, threshold)
	if a.lease.Decision.State != "available" {
		return nil, provider.ErrUnavailable
	}
	e.ProviderKind, e.AllowExtraCredits, e.ExpectedFundingSource = source, &allow, a.lease.Decision.FundingKind
	request, err := p.Prepare(ctx, in)
	if err != nil {
		return nil, err
	}
	if provider.Validate(request, base) != nil {
		request.Body.Close()
		return nil, unsafeTarget
	}
	if err := probe.Inject(request, c, p); err != nil {
		request.Body.Close()
		return nil, err
	}
	a.body = request.Body
	a.dispatch = func(send context.Context) (*http.Response, error) {
		tr := transport.New(transport.Options{Kind: wire, Socket: w.socket, PoolScope: "probe:" + rand.Text(), Connect: a.connect, Head: a.head, UploadIdle: w.UploadIdleTimeout, Proxy: endpoint})
		defer tr.CloseIdleConnections()
		permit, cancel := context.WithCancel(send)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		if !w.authorized(permit, ctx, a, before.Revision) {
			request.Body.Close()
			return nil, provider.ErrUnavailable
		}
		return tr.RoundTrip(request.WithContext(transport.WithSendExpiry(send, a.lease.ValidUntil())))
	}
	return a, nil
}

func (w *Worker) probe(ctx, active context.Context, id string, cfg schedule) error {
	a, err := w.prepare(ctx, id, cfg)
	if err != nil {
		return err
	}
	return w.execute(ctx, active, a)
}
func (w *Worker) execute(ctx, active context.Context, a *attempt) error {
	e := &a.event
	checkSchedule := func(ctx context.Context, tx *sql.Tx) error {
		query := policySQL
		if !w.sqlite {
			query += " FOR SHARE"
		}
		cfg, err := settings(tx.QueryRowContext(ctx, query))
		if err != nil {
			return err
		}
		if !cfg.Test.Enabled() || cfg.Test != a.schedule || cfg.Test != w.activeSchedule() {
			return unsafeTarget
		}
		return nil
	}
	if err := w.pipeline.AdmitProbe(ctx, w.db, w.sqlite, *e, checkSchedule); err != nil {
		a.body.Close()
		return err
	}
	facts, sendErr := a.send(active)
	if active.Err() != nil && e.DeliveryOutcome != "delivered" && e.UpstreamStatusCode < 400 {
		w.forced.Add(1)
		e.Outcome, e.DeliveryOutcome, e.ErrorCode = "cancelled", "disconnected", "server_shutting_down"
		e.ErrorSummary = "The gateway is shutting down."
	}
	if err := a.complete(facts); err != nil {
		slog.Error("accounting_reconciliation_required", "id", e.ID)
		return err
	}
	finish, cancel := routing.CompletionContext(ctx, 10*time.Second)
	defer cancel()
	err := w.pipeline.Finish(finish, w.db, w.sqlite, *e)
	if w.Logs != nil {
		w.Logs.TryEnqueue(requestlog.NewEntry(*e, requestlog.Client{}))
	}
	if err != nil {
		return err
	}
	if ctx.Err() != nil || active.Err() != nil || e.UpstreamStatusCode == 0 {
		return sendErr
	}
	if e.Outcome == "succeeded" && a.disabled && a.schedule.Recover {
		return w.transition(ctx, report{version: a.lease.Disable.Version}, a)
	}
	// A partial body cannot override a rejection established by status and headers.
	var failure, disable string
	if e.DeliveryOutcome == "delivered" {
		failure, disable = facts.FailureCode(), facts.DisableCode()
	}
	if e.Outcome == "failed" && w.rt.ObserveFailure(ctx, w.db, w.sqlite, a.lease.Candidate, a.lease.Decision, a.provider, e.UpstreamStatusCode, failure, a.headers) {
		return sendErr
	}
	if e.UpstreamStatusCode >= 300 && !facts.ModelError {
		w.Report(a.lease.Disable, e.UpstreamStatusCode, disable)
	}
	return sendErr
}

func (a *attempt) send(parent context.Context) (upstream.Facts, error) {
	e := &a.event
	e.ErrorCode = "scheduled_test_upstream_unavailable"
	e.DeliveryOutcome = "not_committed"
	ctx, cancel := context.WithTimeout(parent, upstream.RequestLimit)
	defer cancel()
	res, err := a.dispatch(ctx)
	if err != nil {
		if err != provider.ErrUnavailable && transport.Classify(err) != transport.NotSent {
			e.UpstreamOutcome = "unknown"
			return upstream.Facts{}, err
		}
		e.UpstreamOutcome = "not_started"
		return upstream.Facts{}, nil
	}
	defer res.Body.Close()
	timer := time.AfterFunc(a.idle, cancel)
	defer timer.Stop()
	e.StatusCode = res.StatusCode
	e.UpstreamStatusCode = res.StatusCode
	e.ErrorCode = "scheduled_test_response_body_error"
	a.headers = res.Header
	sse := strings.EqualFold(strings.TrimSpace(strings.SplitN(res.Header.Get("Content-Type"), ";", 2)[0]), "text/event-stream")
	sse = sse || a.streamRequired && e.StatusCode >= 200 && e.StatusCode < 300
	o := provider.ResponseObserver(a.provider, a.op, sse, e.StatusCode, a.payload)
	source, closeAll, err := provider.DecodeResponse(res.Body, res.Header)
	defer closeAll()
	if err != nil {
		return upstream.Facts{}, err
	}
	var f upstream.Facts
	recordOutput := func() {
		if f.Output && e.TTFTMS == nil {
			ms := int(time.Since(e.StartedAt).Milliseconds())
			e.TTFTMS = &ms
		}
	}
	buf := make([]byte, 64<<10)
	var total int
	var response []byte
	for {
		n, err := source.Read(buf)
		if n > 0 {
			timer.Reset(a.idle)

			total += n
			if total > 1<<20 {
				e.ErrorCode = "scheduled_test_response_too_large"
				return f, nil
			}

			o.Push(buf[:n])
			f = o.Snapshot()
			recordOutput()
			if sse && e.StatusCode >= 200 && e.StatusCode < 300 && f.Terminal != "" {
				break
			}
			if !sse && res.StatusCode < 300 {
				response = append(response, buf[:n]...)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return f, err
		}
	}

	f = o.Finish()
	e.DeliveryOutcome = "delivered"
	recordOutput()
	var envelope struct {
		Status string
		Error  json.RawMessage
	}
	invalid := !sse && (json.Unmarshal(response, &envelope) != nil || (envelope.Status != "" && envelope.Status != "completed") || (len(envelope.Error) > 0 && string(envelope.Error) != "null"))
	if e.StatusCode < 200 || e.StatusCode >= 300 {
		e.ErrorCode = "scheduled_test_http_error"
	} else if invalid || total == 0 || f.Terminal != "completed" {
		e.ErrorCode = "scheduled_test_response_error"
	} else {
		e.ErrorCode = ""
		e.Outcome = "succeeded"
	}
	return f, nil
}

func (a *attempt) complete(f upstream.Facts) error {
	e := &a.event
	switch e.ErrorCode {
	case "scheduled_test_upstream_unavailable":
		e.ErrorSummary = "The scheduled probe could not reach the upstream."
	case "scheduled_test_response_too_large":
		e.ErrorSummary = "The scheduled probe response exceeded 1 MiB."
	case "scheduled_test_response_body_error":
		e.ErrorSummary = "The scheduled probe could not read the upstream response."
	case "scheduled_test_http_error":
		e.ErrorSummary = fmt.Sprintf("The upstream returned HTTP %d.", e.StatusCode)
	case "scheduled_test_response_error":
		e.ErrorSummary = "The scheduled probe did not receive a valid completed response."
	}
	if e.Outcome != "succeeded" {
		e.ErrorCode = cmp.Or(f.ErrorCode, e.ErrorCode)
		e.ErrorSummary = cmp.Or(f.ErrorSummary, e.ErrorSummary)
	}
	e.TotalDurationMS = int(time.Since(e.StartedAt).Milliseconds())
	e.CompletedAt = time.Now().UTC()
	e.ResponseModel = f.Model
	observed := provider.ObserveFunding(a.provider, a.headers, f)
	e.ActualFundingSource, e.CreditsCost, e.CreditsUnit = observed.Source, observed.CreditsCost, observed.CreditsUnit
	if e.StatusCode >= 300 {
		e.UpstreamOutcome = "failed"
	} else if e.StatusCode != 0 {
		e.UpstreamOutcome = cmp.Or(f.Terminal, "incomplete")
	}
	e.UsageState = cmp.Or(f.UsageState, "missing")
	pricing := metering.Pricing{
		Policy: a.policy, Base: a.price, Currency: "USD", Effective: a.effective, Multiplier: a.multiplier,
	}
	if err := pricing.Apply(e, f, a.payload); err != nil {
		slog.Error("request_pricing_failed", "id", e.ID, "error", err)
		e.Price = nil
	}
	return e.Meter()
}

func (w *Worker) authorized(ctx, schedule context.Context, a *attempt, revision uint64) bool {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	now := "clock_timestamp()"
	if w.sqlite {
		now = "ag_now()"
	}
	var valid int
	if tx.QueryRowContext(ctx, `SELECT 1 FROM users u JOIN api_keys k ON k.user_id=u.id WHERE u.id=$1 AND k.id=$2 AND k.is_system AND u.is_system AND k.deleted_at IS NULL AND u.deleted_at IS NULL AND u.status='active' AND u.role='admin' AND k.status='active' AND (k.expires_at IS NULL OR k.expires_at>`+now+`)`, userID, keyID).Scan(&valid) != nil {
		return false
	}
	cfg, err := settings(tx.QueryRowContext(ctx, policySQL))
	if err != nil || !cfg.Test.Enabled() || cfg.Test != a.schedule {
		return false
	}
	bindings, err := routing.DisableBindings(ctx, tx, w.sqlite, &cfg, a.lease.ID)
	b := bindings[a.lease.ID]
	if err != nil || b == nil || b.Disabled != a.disabled {
		return false
	}
	b.Version.ForProbe(cfg.Test, b.TestModel, b.PricingModel)
	if b.Version != a.lease.Disable.Version {
		return false
	}
	var record quota.Record
	if c := a.lease.Candidate; c.Credential != "" {
		record, err = quota.Get(ctx, tx, c.Credential, time.Now())
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false
		}
	}
	current := *a.lease.Candidate
	decision := w.rt.ProbeDecision(&current, a.provider, record.Snapshot, record.FreshUntil, b.Threshold)
	if decision.State != "available" || decision.FundingKind != a.lease.Decision.FundingKind || tx.Commit() != nil {
		return false
	}
	snap := w.rt.View()
	if snap == nil || snap.Settings.Test != a.schedule {
		return false
	}
	p := w.rt.Status()
	if ctx.Err() != nil || schedule.Err() != nil || !p.Available || p.Revision != revision || !w.pipeline.CanDispatch() {
		return false
	}
	ok, _ := w.rt.Confirm(snap, a.lease.ValidUntil())
	if ok && w.testAfterPermit != nil {
		w.testAfterPermit()
	}
	return ok
}
