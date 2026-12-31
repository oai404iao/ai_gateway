package relay

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/oai404iao/ai_gateway/internal/pipeline"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/urp"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func (q *attempt) targetOperation() string {
	return cmp.Or(q.candidate.TargetOperation, q.ev.Operation)
}
func (q *attempt) pipeline() pipeline.Plan {
	c := q.candidate
	o := urp.Options{Source: q.ev.Operation, Target: q.targetOperation(), Model: q.in.Model, UpstreamModel: c.Model, Provider: c.Provider, Stream: q.in.Stream}
	plan := pipeline.Plan{Options: o, Client: string(q.in.client.Kind), DSL: c.Plan}
	if urp.Supported(o.Source, o.Target) {
		plan.Scripts = c.Scripts
	}
	return plan
}

func (s *Service) streamMismatch(route *routing.Route, key *routing.Key, pref routing.Preference) bool {
	other := *route
	other.Candidates = nil
	for _, c := range route.Candidates {
		if c.TargetOperation != "" && c.TargetOperation != route.Operation {
			other.Candidates = append(other.Candidates, c)
		}
	}
	pref.Stream = !pref.Stream
	return len(other.Candidates) > 0 && s.State.CanPick(&other, key, pref)
}
func preparationError(err error, invalid *ws.Error) error {
	var script *pipeline.ScriptError
	var unsupported *urp.Unsupported
	switch {
	case errors.As(err, &script):
		if errors.Is(err, quickjs.ErrBusy) {
			return failure(503, "script_busy", "", gatewayErrors["script_busy"])
		}
		return failure(500, "script_apply_failed", "", gatewayErrors["script_apply_failed"])
	case errors.As(err, &unsupported):
		return unsupported
	default:
		return invalid
	}
}
func writeProblem(w http.ResponseWriter, op string, p *ws.Error) error {
	if op != "anthropic_messages" && op != "gemini_generate_content" {
		return p.WriteHTTP(w)
	}
	switch p.Code {
	case "unsupported_conversion", "script_busy", "script_apply_failed", "response_transform_failed":
	default:
		return p.WriteHTTP(w)
	}
	// These envelopes reserve error.code for the HTTP status or omit it entirely.
	message := p.Code
	if p.Param != "" {
		message += " " + p.Param
	}
	body, _ := json.Marshal(map[string]string{"message": message + ": " + p.Message})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(p.Status)
	_, err := w.Write(urp.ConvertError(urp.Options{Source: op, Target: "responses"}, p.Status, body))
	return err
}
