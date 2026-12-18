package probe

import (
	"bytes"
	"cmp"
	"context"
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
	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/connector"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

func (w *Worker) round(ctx context.Context, cfg schedule) {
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
	if w.j == nil || w.identity(ctx) != nil {
		slog.Warn("scheduled probe journal or system identity unavailable")
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		latest, err := settings(w.db.QueryRowContext(ctx, policySQL))
		if err != nil || latest.Test != cfg {
			return
		}
		if err = w.probe(ctx, id, cfg); err != nil {
			slog.Warn("scheduled probe skipped or failed", "capability", id)
		}
	}
}

var unsafeTarget = errors.New("unsafe scheduled test target")

type attempt struct {
	event                           ledger.Event
	revision, model, op, multiplier string
	disabled                        bool
	price                           billing.Price
	effective                       time.Time
	policy                          billing.Advanced
	payload, failureBody            []byte
	dispatch                        func(context.Context) (*http.Response, error)
	connect, head, idle             time.Duration
}

func (w *Worker) prepare(ctx context.Context, id string, cfg schedule) (*attempt, error) {
	if !cfg.valid() {
		return nil, unsafeTarget
	}
	a := &attempt{}
	e := &a.event
	var base, kind, header, secret, compression string
	var scope, template, override, policy []byte
	var effective any
	var connect, head, idle sql.NullInt64
	var provider, account string
	var fedramp, proxied bool
	var settings, bypass []byte
	var via routing.Proxy
	hosts, now := "to_json(p.no_proxy_hosts)", "now()"
	if w.sqlite {
		hosts, now = "p.no_proxy_hosts", "ag_now()"
	}
	err := w.db.QueryRowContext(ctx, `SELECT c.test_model,c.operation,c.revision,c.auto_disabled,c.request_compression,CAST(c.billing_multiplier AS TEXT),c.override_document,t.document,
 g.id,a.base_url,coalesce(CAST(k.id AS TEXT),''),coalesce(k.kind,''),coalesce(k.header_name,''),coalesce(o.access_token,k.secret,''),k.allowed_base_urls,
 a.connector_kind,coalesce(o.account_id,''),coalesce(o.is_fedramp,false),ps.settings_value,
 p.id IS NOT NULL,coalesce(p.proxy_url,''),p.username,p.password,`+hosts+`,
 a.connect_timeout_ms,a.response_header_timeout_ms,a.stream_idle_timeout_ms,m.id,m.price_unit_tokens,CAST(m.input_unit_price AS TEXT),CAST(m.cached_input_unit_price AS TEXT),CAST(m.cache_write_unit_price AS TEXT),CAST(m.output_unit_price AS TEXT),m.price_effective_at,m.advanced_billing
 FROM channel_capabilities c JOIN upstream_channels ch ON ch.id=c.channel_id JOIN routing_groups g ON g.id=ch.group_id JOIN upstream_accesses a ON a.id=ch.access_id JOIN models m ON m.id=c.test_pricing_model_id
 JOIN channel_identity_registry ci ON ci.id=c.id AND ci.capability_id=c.id JOIN group_identity_registry gi ON gi.id=g.id
 LEFT JOIN config_templates t ON t.id=c.config_template_id AND t.enabled LEFT JOIN upstream_credentials k ON k.id=ch.credential_id AND k.connector_kind=a.connector_kind AND k.enabled AND k.deleted_at IS NULL
 LEFT JOIN proxies p ON p.id=a.proxy_id AND p.enabled
 LEFT JOIN codex_oauth_credentials o ON o.channel_id=k.id AND o.plugin_id='codex' AND a.connector_kind='codex'
  AND o.enabled AND NOT o.reauth_required AND o.deleted_at IS NULL AND o.runtime_status='active' AND (o.access_token_expires_at IS NULL OR o.access_token_expires_at>`+now+`)
 LEFT JOIN plugin_settings ps ON ps.plugin_id=a.connector_kind AND ps.schema_version=1
 WHERE c.id=$1 AND c.enabled AND c.deleted_at IS NULL AND c.test_model IS NOT NULL AND ch.enabled AND ch.deleted_at IS NULL AND g.enabled AND g.deleted_at IS NULL AND a.enabled AND a.deleted_at IS NULL
  AND (a.connector_kind='general' OR (a.connector_kind='codex' AND o.channel_id IS NOT NULL)) AND (a.proxy_id IS NULL OR p.id IS NOT NULL)
  AND (ch.credential_id IS NULL OR k.id IS NOT NULL) AND (c.config_template_id IS NULL OR t.id IS NOT NULL) AND m.enabled AND m.deleted_at IS NULL AND m.currency='USD'`, id).Scan(
		&a.model, &a.op, &a.revision, &a.disabled, &compression, &a.multiplier, &override, &template,
		&e.ChannelGroupID, &base, &e.UpstreamCredentialID, &kind, &header, &secret, &scope,
		&provider, &account, &fedramp, &settings, &proxied, &via.URL, &via.Username, &via.Password, &bypass,
		&connect, &head, &idle, &e.ModelID, &a.price.Unit, &a.price.Input, &a.price.Cached,
		&a.price.CacheWrite, &a.price.Output, &effective, &policy,
	)
	if err != nil {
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
	base, err = target.NormalizeBase(base)
	if err != nil {
		return nil, unsafeTarget
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" && (!net.ParseIP(u.Hostname()).IsLoopback() || kind != "" && kind != "codex_oauth") {
		return nil, unsafeTarget
	}
	var endpoint *url.URL
	if proxied {
		var rules []string
		endpoint = proxy.WithCredentials(proxy.Endpoint(via.URL), via.Username, via.Password)
		if endpoint == nil || json.Unmarshal(bypass, &rules) != nil {
			return nil, unsafeTarget
		}
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		for _, rule := range rules {
			rule = strings.TrimSuffix(strings.ToLower(rule), ".")
			if host == rule || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
				endpoint = nil
				break
			}
		}
		if endpoint != nil && u.Scheme == "http" && !net.ParseIP(endpoint.Hostname()).IsLoopback() {
			return nil, unsafeTarget
		}
	}
	if kind != "" {
		var allowed []string
		if secret == "" || strings.ContainsAny(secret, "\r\n") || json.Unmarshal(scope, &allowed) != nil || !slices.ContainsFunc(allowed, func(x string) bool { v, err := target.NormalizeBase(x); return err == nil && v == base }) {
			return nil, unsafeTarget
		}
	}
	snap := w.rt.Current()
	if snap == nil {
		return nil, unsafeTarget
	}
	defaults := snap.Settings.Upstream
	timeout := func(ms sql.NullInt64, d int) time.Duration {
		if ms.Valid {
			return time.Duration(ms.Int64) * time.Millisecond
		}
		return time.Duration(d) * time.Second
	}
	a.connect = timeout(connect, defaults.Connect)
	a.head = timeout(head, defaults.Head)
	a.idle = timeout(idle, defaults.Idle)
	if a.connect <= 0 || a.head <= a.connect || a.idle <= 0 {
		return nil, unsafeTarget
	}
	path, format := "/v1/responses", "open_ai_responses"
	prompt := strings.TrimSpace(cfg.Prompt)
	body := map[string]any{"model": a.model, "stream": provider == "codex"}
	switch a.op {
	case "responses":
		body["input"] = prompt
	case "chat_completion":
		path, format = "/v1/chat/completions", "open_ai_chat_completions"
		body["messages"] = []map[string]string{{"role": "user", "content": prompt}}
	default:
		return nil, unsafeTarget
	}
	plan, err := transform.Compile(format, a.op, template, override)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(body)
	a.payload, err = plan.RequestJSON(raw)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Model  string
		Stream bool
		Tier   string `json:"service_tier"`
	}
	if json.Unmarshal(a.payload, &parsed) != nil || parsed.Model != a.model || parsed.Stream != (provider == "codex") {
		return nil, unsafeTarget
	}
	headers := http.Header{"Content-Type": {"application/json"}}
	if plan.RequestHeaders(headers) != nil {
		return nil, unsafeTarget
	}
	tier := parsed.Tier
	if tier == "" {
		tier = headers.Get("openai-service-tier")
	}
	e.RequestedServiceTier, err = a.policy.ValidateTier(tier)
	if err != nil {
		return nil, err
	}
	e.ID = uuid.NewString()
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
	if provider == "codex" {
		if w.child == nil || kind != "codex_oauth" || a.op != "responses" {
			return nil, unsafeTarget
		}
		cmd := connector.Request{ID: e.ID, Attempt: 1, Base: base, Operation: a.op, Token: secret, Body: a.payload, Metadata: map[string]any{
			"credential_id": e.UpstreamCredentialID, "account_id": account, "is_fedramp": fedramp, "compression": compression,
			"connect_ms": a.connect.Milliseconds(), "header_ms": a.head.Milliseconds(), "idle_ms": a.idle.Milliseconds(),
		}}
		if len(settings) > 0 {
			cmd.Metadata["settings"] = json.RawMessage(settings)
		}
		if endpoint != nil {
			cmd.Proxy = &via
		}
		for k, vs := range headers {
			for _, v := range vs {
				cmd.Headers = append(cmd.Headers, [2]string{strings.ToLower(k), v})
			}
		}
		a.dispatch = func(ctx context.Context) (*http.Response, error) { return w.child.Do(ctx, cmd) }
		return a, nil
	}
	switch kind {
	case "bearer":
		headers.Set("Authorization", "Bearer "+secret)
	case "header":
		if !target.ValidHeader(header) {
			return nil, unsafeTarget
		}
		headers.Set(header, secret)
	case "":
	default:
		return nil, unsafeTarget
	}
	data := a.payload
	if compression == "zstd" {
		z, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		data = z.EncodeAll(data, nil)
		z.Close()
		headers.Set("Content-Encoding", "zstd")
	}
	request, err := http.NewRequestWithContext(ctx, "POST", base+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header = headers
	request.GetBody = nil
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: a.connect}).DialContext, TLSHandshakeTimeout: a.connect, ResponseHeaderTimeout: a.head, DisableKeepAlives: true, DisableCompression: true}
	if endpoint != nil {
		proxy.Configure(tr, endpoint, a.connect)
	}
	a.dispatch = func(ctx context.Context) (*http.Response, error) { return tr.RoundTrip(request.WithContext(ctx)) }
	return a, nil
}

func (w *Worker) probe(ctx context.Context, id string, cfg schedule) error {
	a, err := w.prepare(ctx, id, cfg)
	if err != nil {
		return err
	}
	e := &a.event
	intent, _ := json.Marshal(e)
	if err = w.j.Admit(e.ID, intent); err != nil {
		return err
	}
	facts, err := a.send(ctx)
	if err != nil {
		slog.Error("request_log_reconciliation_required", "id", e.ID)
		return err
	}
	if err = a.complete(facts); err != nil {
		slog.Error("request_log_reconciliation_required", "id", e.ID)
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err = w.j.Finish(e.ID, data); err != nil {
		slog.Error("request_log_reconciliation_required", "id", e.ID)
		return err
	}
	if e.Outcome == "succeeded" && a.disabled && cfg.Recover {
		return w.transition(ctx, report{id: id}, a.revision)
	}
	if e.StatusCode >= 300 {
		w.Report(id, e.StatusCode, a.failureBody)
	}
	return nil
}

func (a *attempt) send(parent context.Context) (upstream.Facts, error) {
	e := &a.event
	e.ErrorCode = "scheduled_test_upstream_unavailable"
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	timer := time.AfterFunc(a.head, cancel)
	defer timer.Stop()
	res, err := a.dispatch(ctx)
	if err != nil {
		if errors.Is(err, connector.ErrUncertain) || errors.Is(err, connector.ErrProtocol) {
			return upstream.Facts{}, err
		}
		return upstream.Facts{}, nil
	}
	defer res.Body.Close()
	timer.Reset(a.idle)
	e.StatusCode = res.StatusCode
	sse := strings.EqualFold(strings.TrimSpace(strings.SplitN(res.Header.Get("Content-Type"), ";", 2)[0]), "text/event-stream")
	stream, external := res.Body.(*connector.Stream)
	var o *upstream.Observer
	if external {
		sse = true
	} else {
		o = upstream.NewObserver(a.op, sse)
		o.SetStatus(e.StatusCode)
	}
	var f upstream.Facts
	buf := make([]byte, 64<<10)
	var total int
	var response []byte
	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			timer.Reset(a.idle)
			if e.TTFTMS == nil {
				ms := int(time.Since(e.StartedAt).Milliseconds())
				e.TTFTMS = &ms
			}
			total += n
			if total > 1<<20 {
				e.ErrorCode = "scheduled_test_response_too_large"
				return f, nil
			}
			if external {
				f = stream.Facts
			} else {
				o.Push(buf[:n])
				f = o.Snapshot()
			}
			if sse && e.StatusCode >= 200 && e.StatusCode < 300 && f.Terminal != "" {
				break
			}
			if !sse && res.StatusCode < 300 {
				response = append(response, buf[:n]...)
			}
			if res.StatusCode >= 300 && len(a.failureBody) < 64<<10 {
				a.failureBody = append(a.failureBody, buf[:min(n, (64<<10)-len(a.failureBody))]...)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if external {
				return f, connector.ErrUncertain
			}
			e.ErrorCode = "scheduled_test_response_body_error"
			return f, nil
		}
	}
	if external {
		f = stream.Facts
	} else {
		f = o.Finish()
	}
	var envelope struct {
		Status string
		Error  json.RawMessage
	}
	invalid := !sse && (json.Unmarshal(response, &envelope) != nil || (envelope.Status != "" && envelope.Status != "completed") || (len(envelope.Error) > 0 && string(envelope.Error) != "null"))
	if e.StatusCode < 200 || e.StatusCode >= 300 {
		e.ErrorCode = "scheduled_test_http_error"
	} else if invalid || total == 0 || f.MissingTerminal || f.Terminal == "failed" || f.Terminal == "interrupted" || external && f.Terminal != "completed" {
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
	e.ServiceTier = billing.EffectiveTier(f.ServiceTier, e.RequestedServiceTier)
	var usage *billing.Usage
	var input int64
	if u := f.Usage; u != nil && !f.UsageInvalid {
		input = u.InputTokens
		usage = &billing.Usage{Input: input, Cached: u.CachedInputTokens, CacheWrite: u.CacheWriteTokens, Output: u.OutputTokens, Reasoning: u.ReasoningTokens}
		e.Usage = &ledger.Usage{InputTokens: input, CachedInputTokens: usage.Cached, CacheWriteTokens: usage.CacheWrite, OutputTokens: usage.Output, ReasoningTokens: usage.Reasoning}
	}
	price, peak, err := a.policy.Effective(a.price, input, e.StartedAt, a.payload, e.ServiceTier, a.multiplier)
	if err != nil {
		return err
	}
	e.PeakPricing = peak
	e.Price = &ledger.Price{Currency: "USD", UnitTokens: price.Unit, EffectiveAt: a.effective, InputUnitPrice: price.Input, CachedInputUnitPrice: price.Cached, CacheWriteUnitPrice: price.CacheWrite, OutputUnitPrice: price.Output}
	cost, err := billing.Charge(price, usage, e.Outcome)
	if cost != nil {
		e.CostAmount = *cost
	}
	return err
}
