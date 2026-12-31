package scriptpreview

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/pipeline"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

type delivery struct {
	Events []json.RawMessage `json:"events"`
	Text   string            `json:"text"`
	done   bool
}

func (d *delivery) present(ctx context.Context, plan pipeline.Plan, events []json.RawMessage) (bool, error) {
	d.Events = []json.RawMessage{}
	if len(events) == 0 {
		return false, nil
	}
	stream := plan.Options.Stream
	if !stream && len(events) != 1 {
		return false, errors.New("expected a single JSON response")
	}
	w := plan.Presentation(ctx, io.Discard, stream, 200)
	defer w.Close()
	w.PostProcess = func(b []byte) []byte {
		if string(b) == "[DONE]" {
			d.done = true
		} else {
			d.Events = append(d.Events, bytes.Clone(b))
		}
		return b
	}
	for _, event := range events {
		if jsontext.Value(event).Kind() != '{' {
			return false, errors.New("expected JSON event object")
		}
		if stream && plan.Options.Provider == "codex" && plan.Options.Target == "responses" {
			m, _ := decode(event).(map[string]any)
			kind, _ := m["type"].(string)
			if m["error"] == nil && continuation.IsControl(kind) {
				continue
			}
		}
		data := event
		if stream {
			var frame bytes.Buffer
			frame.WriteString("data: ")
			if err := json.Compact(&frame, event); err != nil {
				return false, err
			}
			frame.WriteString("\n\n")
			data = frame.Bytes()
		}
		if _, err := w.Write(data); err != nil {
			return false, err
		}
	}
	if stream && plan.Options.Target == "chat_completion" {
		if _, err := io.WriteString(w, "data: [DONE]\n\n"); err != nil {
			return false, err
		}
	}
	if err := w.Finish(); err != nil {
		return false, err
	}
	if w.ScriptError != nil {
		return false, w.ScriptError
	}
	d.Text = visibleText(plan.Options.Source, d.Events)
	return w.Replayable(), nil
}

// Only project the already delivered content. A Responses terminal snapshot
// replaces the earlier deltas; it does not contribute another copy of them.
func visibleText(operation string, events []json.RawMessage) string {
	obj := func(v any) map[string]any { m, _ := v.(map[string]any); return m }
	arr := func(v any) []any { a, _ := v.([]any); return a }
	var out strings.Builder
	write := func(v any) { s, _ := v.(string); out.WriteString(s) }
	for _, data := range events {
		m := obj(decode(data))
		switch operation {
		case "responses":
			switch m["type"] {
			case "response.output_text.delta":
				write(m["delta"])
			case "response.completed", "response.incomplete":
				m = obj(m["response"])
			}
			if output := arr(m["output"]); len(output) > 0 {
				out.Reset()
				for _, item := range output {
					for _, part := range arr(obj(item)["content"]) {
						if obj(part)["type"] == "output_text" {
							write(obj(part)["text"])
						}
					}
				}
			}
		case "chat_completion":
			for _, choice := range arr(m["choices"]) {
				write(obj(obj(choice)["delta"])["content"])
				write(obj(obj(choice)["message"])["content"])
			}
		case "anthropic_messages":
			for _, part := range []any{m["content_block"], m["delta"]} {
				if obj(part)["type"] == "text" || obj(part)["type"] == "text_delta" {
					write(obj(part)["text"])
				}
			}
			for _, part := range arr(m["content"]) {
				if obj(part)["type"] == "text" {
					write(obj(part)["text"])
				}
			}
		case "gemini_generate_content":
			for _, candidate := range arr(m["candidates"]) {
				for _, part := range arr(obj(obj(candidate)["content"])["parts"]) {
					if obj(part)["thought"] != true {
						write(obj(part)["text"])
					}
				}
			}
		}
	}
	return out.String()
}

type comparison struct {
	Matched bool                `json:"matched"`
	Reason  continuation.Reason `json:"reason"`
	Skipped int                 `json:"skipped"`
	Suffix  json.RawMessage     `json:"suffix,omitempty"`
}

func compare(in input, out, next report, replay bool) comparison {
	if out.Target != "responses" || out.Provider != "codex" {
		return comparison{Reason: "unsupported_target"}
	}
	if len(in.Events) == 0 {
		return comparison{Reason: "no_events"}
	}
	profile, ok := continuation.SourceProfile(in.Operation, in.Client)
	if !ok {
		return comparison{Reason: "unsupported_source"}
	}
	if urp.HasSyntheticCallID(out.Losses) || urp.HasSyntheticCallID(next.Losses) {
		return comparison{Reason: "synthetic_call_id"}
	}
	if !continuation.ValidJSON(in.Request) || len(in.Next) > 0 && !continuation.ValidJSON(in.Next) {
		return comparison{Reason: "unsupported"}
	}
	full, why := continuation.Parse(out.Effective, profile)
	if why != "" {
		return comparison{Reason: why}
	}
	r := continuation.NewRecorder(full, "", false)
	for _, event := range in.Events {
		if why = r.Raw(event); why != "" {
			return comparison{Reason: why}
		}
	}
	for _, event := range out.Delivery.Events {
		r.Delivered(event)
	}
	if out.Delivery.done {
		r.Delivered([]byte("[DONE]"))
	}
	proof, _, why := r.Finish(true)
	if why != "" {
		return comparison{Reason: why}
	}
	if !replay {
		return comparison{Reason: "not_replayable"}
	}
	if len(next.Effective) == 0 {
		return comparison{Reason: "no_next_request"}
	}
	other, why := continuation.Parse(next.Effective, profile)
	if why != "" {
		return comparison{Reason: why}
	}
	decision := continuation.Compare(other, []continuation.Proof{proof})
	if decision.Index < 0 {
		return comparison{Reason: decision.Reason}
	}
	return comparison{Matched: true, Reason: continuation.Reason(decision.Kind), Skipped: decision.From, Suffix: other.Suffix(decision.From)}
}
