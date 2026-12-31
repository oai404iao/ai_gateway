// Package pipeline prepares channel requests and delivers upstream results for both relay and preview.
package pipeline

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/protocol"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

type Plan struct {
	Options  urp.Options
	Scripts  []quickjs.Binding
	DSL      *transform.Plan
	Template *transform.Plan
	Client   string
	Preview  bool
	Log      func(string)
	Step     func(stage string, position int, before, after []byte)
}

type ScriptError struct {
	Stage string
	Err   error
}

func (e *ScriptError) Error() string { return e.Stage + ": " + e.Err.Error() }
func (e *ScriptError) Unwrap() error { return e.Err }

func (p Plan) meta() quickjs.Meta {
	o := p.Options
	return quickjs.Meta{Client: p.Client, Source: o.Source, Target: o.Target, Provider: o.Provider, Model: o.Model, UpstreamModel: o.UpstreamModel, Stream: o.Stream, Preview: p.Preview, Log: p.Log}
}

func (p Plan) apply(ctx context.Context, stage string, body []byte) ([]byte, error) {
	if len(p.Scripts) == 0 || !quickjs.Has(p.Scripts, stage) {
		return body, nil
	}
	fn := quickjs.Request
	if stage == "wire" {
		fn = quickjs.Wire
	}
	meta := p.meta()
	meta.Budget = new(quickjs.Budget)
	for i := 0; i < len(p.Scripts); {
		end := len(p.Scripts)
		if p.Step != nil {
			end = i + 1
		}
		next, err := fn(ctx, p.Scripts[i:end], meta, body)
		if err != nil {
			return nil, &ScriptError{stage, err}
		}
		if p.Step != nil {
			p.Step(stage, i, body, next)
		}
		body, i = next, end
	}
	return body, nil
}

// Prepare stops before session identity mapping. This complete channel body is the pricing input.
func (p Plan) Prepare(ctx context.Context, pr provider.Provider, in *provider.Input) ([]urp.Loss, error) {
	o := p.Options
	if p.DSL == nil {
		p.DSL = new(transform.Plan)
	}
	if in.Operation == "images_edit" {
		return nil, in.PrepareTransform(pr, p.DSL)
	}
	body, err := p.apply(ctx, "request", in.Body)
	if err != nil {
		return nil, err
	}
	var losses []urp.Loss
	cross := o.Source != o.Target
	if cross {
		if in.TierFromHeader != "" && o.Target != "responses" && o.Target != "chat_completion" {
			return nil, &urp.Unsupported{Path: "/service_tier", Reason: "target does not support the requested tier header"}
		}
		in.Path, in.Query = targetPath(o)
		protocol.ForOperation(o.Target).DefaultHeaders(in.Headers)
		in.Body, losses, err = urp.ConvertRequest(o, body)
	} else if o.Model != o.UpstreamModel {
		in.Body, err = (policy.Request{Model: o.Model, Body: body}).ForModel(o.UpstreamModel)
	} else {
		in.Body = bytes.Clone(body)
	}
	if err != nil {
		return losses, err
	}
	if p.Step != nil {
		p.Step("encode", -1, body, in.Body)
	}
	if p.Step == nil && !cross && len(p.Scripts) == 0 {
		return nil, in.PrepareTransform(pr, p.DSL)
	}
	encoded := in.Body
	var wire []byte
	err = in.PrepareTransformWith(pr, p.DSL, func(b []byte) ([]byte, error) {
		next, e := p.DSL.RequestJSON(b)
		if e != nil {
			return nil, e
		}
		if p.Step != nil {
			intermediate := b
			if p.Template != nil {
				intermediate, e = p.Template.RequestJSON(b)
				if e != nil {
					return nil, e
				}
			}
			p.Step("dsl_template", -1, b, intermediate)
			p.Step("dsl_override", -1, intermediate, next)
		}
		wire, e = p.apply(ctx, "wire", next)
		return wire, e
	})
	if err != nil {
		return losses, err
	}
	if p.Step != nil {
		p.Step("filter", -1, wire, in.Body)
	}
	if cross {
		// Provider policy runs after the pricing snapshot and may remove a required constraint.
		in.ValidateBody = func(final []byte) error { return urp.ValidateFinal(o, encoded, final) }
		if !bytes.Equal(encoded, in.Body) {
			err = in.ValidateBody(in.Body)
		}
	}
	return losses, err
}

func targetPath(o urp.Options) (string, string) {
	switch o.Target {
	case "responses":
		return "/v1/responses", ""
	case "chat_completion":
		return "/v1/chat/completions", ""
	case "anthropic_messages":
		return "/v1/messages", ""
	case "gemini_generate_content":
		base := "/v1beta/models/" + o.UpstreamModel + ":"
		if o.Stream {
			return base + "streamGenerateContent", "alt=sse"
		}
		return base + "generateContent", ""
	}
	return "", ""
}

func IncludeUsage(body []byte) bool {
	var input struct {
		Options struct {
			Usage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	return json.Unmarshal(body, &input) == nil && input.Options.Usage
}
