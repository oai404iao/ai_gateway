// Package scriptpreview runs the request and presentation pipeline without a relay or transport.
package scriptpreview

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/pipeline"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

type input struct {
	SDKVersion   int               `json:"sdk_version"`
	Source       string            `json:"source"`
	CapabilityID string            `json:"capability_id"`
	Model        string            `json:"upstream_model"`
	Operation    string            `json:"operation"`
	Client       string            `json:"client"`
	Stream       bool              `json:"stream"`
	Config       json.RawMessage   `json:"config"`
	Position     json.RawMessage   `json:"position"`
	Request      json.RawMessage   `json:"request"`
	Events       []json.RawMessage `json:"events"`
	Next         json.RawMessage   `json:"next_request"`
}

func (in input) parse(body []byte) (policy.Request, error) {
	req, err := policy.Parse(in.Operation, body, nil)
	if in.Operation == "gemini_generate_content" {
		// Gemini selects streamGenerateContent in the URL, not in the body.
		req.Stream = in.Stream
	}
	return req, err
}

type report struct {
	Operation    string                 `json:"operation"`
	Target       string                 `json:"target_operation"`
	Provider     string                 `json:"provider"`
	Model        string                 `json:"upstream_model"`
	ConfigSchema json.RawMessage        `json:"config_schema"`
	Bindings     []binding              `json:"bindings"`
	Effective    json.RawMessage        `json:"effective"`
	Changes      changes                `json:"changes"`
	Losses       []urp.Loss             `json:"losses"`
	Pricing      []billing.RequestMatch `json:"pricing_matches"`
	Delivery     delivery               `json:"delivery"`
	Continuation comparison             `json:"continuation"`
	Logs         []string               `json:"logs"`
}

type problem struct {
	Message string `json:"error"`
	Stage   string `json:"stage"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
}

func reject(w http.ResponseWriter, stage string, err error) {
	p := problem{Message: err.Error(), Stage: stage}
	var js *quickjs.Error
	var unsupported *urp.Unsupported
	switch {
	case errors.Is(err, quickjs.ErrBusy):
		consolehttp.Error(w, 503, "script_busy")
		return
	case errors.As(err, &js):
		p.Path, p.Line, p.Column = js.Path, js.Line, js.Column
		if js.Stage != "" {
			p.Stage = js.Stage
		}
	case errors.As(err, &unsupported):
		p.Stage, p.Path = "encode", unsupported.Path
	case errors.Is(err, provider.ErrInvalid), errors.Is(err, provider.ErrUnavailable):
		p.Stage = "provider"
	}
	consolehttp.Write(w, 422, p)
}

func Handler(db *sql.DB, sqlite bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in input
		if !consolehttp.Read(w, r, consolehttp.BodyLimit, &in) {
			return
		}
		if !consolehttp.ValidID(in.CapabilityID) || in.Model == "" || !urp.Supported(in.Operation, in.Operation) {
			reject(w, "input", errors.New("invalid capability, model or operation"))
			return
		}
		req, err := in.parse(in.Request)
		if err != nil {
			reject(w, "inbound", err)
			return
		}
		var c capability
		ctx := r.Context()
		err = c.load(ctx, db, sqlite, in.CapabilityID, req.Model)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			consolehttp.Error(w, 404, "capability not found")
			return
		case err != nil:
			consolehttp.Error(w, 500, "could not read preview configuration")
			return
		case !slices.Contains(c.models, in.Model):
			reject(w, "upstream_model", errors.New("model not available on this capability"))
			return
		case !urp.Supported(in.Operation, c.target):
			reject(w, "operation", errors.New("unsupported operation pair"))
			return
		}
		out := report{
			Operation: in.Operation, Target: c.target, Provider: c.provider, Model: in.Model,
			Changes: changes{}, Losses: []urp.Loss{}, Pricing: []billing.RequestMatch{}, Logs: []string{},
		}
		if c.pricing != nil {
			if _, err = c.pricing.ValidateTier(req.Tier); err != nil {
				reject(w, "service_tier", err)
				return
			}
		} else {
			out.Logs = append(out.Logs, "No pricing model for this sample.")
		}
		scripts, positions, err := c.prepare(ctx, in, &out)
		if err != nil {
			reject(w, "compile", err)
			return
		}
		plan := pipeline.Plan{
			Options: urp.Options{
				Source: in.Operation, Target: c.target, Model: req.Model, UpstreamModel: in.Model,
				Provider: c.provider, Stream: req.Stream, IncludeUsage: pipeline.IncludeUsage(req.Body),
			},
			Client: cmp.Or(in.Client, string(clientinfo.Other)), Preview: true, DSL: c.dsl, Template: c.template, Scripts: scripts,
			Log: func(s string) { out.Logs = append(out.Logs, s) },
			Step: func(stage string, position int, before, after []byte) {
				if position >= 0 {
					position = positions[position]
				}
				out.Changes.add(stage, position, before, after)
			},
		}
		out.Changes.add("inbound", -1, in.Request, req.Body)
		if err = c.run(ctx, plan, req, &out); err != nil {
			reject(w, "request", err)
			return
		}
		replay, err := out.Delivery.present(ctx, plan, in.Events)
		if err != nil {
			reject(w, "delivery", err)
			return
		}
		var next report
		if len(in.Next) > 0 {
			q, err := in.parse(in.Next)
			if err != nil {
				reject(w, "next_request", err)
				return
			}
			if q.Model != req.Model {
				out.Continuation = comparison{Reason: "scope_changed"}
				consolehttp.Write(w, 200, out)
				return
			}
			if c.pricing != nil {
				if _, err = c.pricing.ValidateTier(q.Tier); err != nil {
					reject(w, "next_request", err)
					return
				}
			}
			plan.Options.Stream = q.Stream
			plan.Step = nil
			if err = c.run(ctx, plan, q, &next); err != nil {
				reject(w, "next_request", err)
				return
			}
		}
		out.Continuation = compare(in, out, next.Effective, replay)
		consolehttp.Write(w, 200, out)
	}
}

func (c *capability) run(ctx context.Context, plan pipeline.Plan, req policy.Request, out *report) error {
	entry, ok := builtin.Default().Lookup(c.provider)
	if !ok {
		return provider.ErrUnavailable
	}
	pr := entry.Provider()
	in := provider.Input{ID: "11111111-1111-4111-8111-111111111111", Base: "https://preview.invalid", Path: "/preview", Operation: c.target,
		Client: clientinfo.Client{Kind: clientinfo.Kind(plan.Client)}, Headers: make(http.Header), SessionSeed: new([32]byte),
		FilterClientMetadata: c.filter, Settings: c.settings, Stream: req.Stream, Body: req.Body}
	losses, err := plan.Prepare(ctx, pr, &in)
	if err != nil {
		return err
	}
	out.Losses = append(out.Losses, losses...)
	if c.pricing != nil {
		out.Pricing, err = c.pricing.PreviewRequest(in.Body)
		if err != nil {
			return err
		}
	}
	if err = in.ApplyRequestHeaders(c.dsl, c.userAgent); err != nil {
		return err
	}
	checked, err := policy.Parse(c.target, in.Body, in.Headers)
	if err != nil {
		return err
	}
	modelOK := checked.Model == plan.Options.UpstreamModel || c.target == "gemini_generate_content" && checked.Model == ""
	streamOK := checked.Stream == req.Stream || c.target == "gemini_generate_content"
	if !modelOK || !streamOK || checked.Tier != req.Tier || checked.Previous != req.Previous {
		return errors.New("request changed a protected field")
	}
	if c.provider == "codex" {
		in.Credential = provider.Credential{ID: "22222222-2222-4222-8222-222222222222", Kind: "oauth", Token: "preview", Data: codex.CredentialData{}}
	}
	prepared, err := pr.Prepare(ctx, in)
	if err != nil {
		return err
	}
	defer prepared.Body.Close()
	out.Effective, err = io.ReadAll(prepared.Body)
	if err != nil {
		return err
	}
	if plan.Step != nil {
		plan.Step("provider", -1, in.Body, out.Effective)
	}
	return nil
}
