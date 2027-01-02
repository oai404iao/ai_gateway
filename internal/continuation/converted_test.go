package continuation

import (
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/urp"
)

func convertedDelivery(t *testing.T, options urp.Options, full Effective, rewrite func(string) string, frames ...string) *Recorder {
	t.Helper()
	r := NewRecorder(full, "", false)
	stream := urp.NewStream(options)
	for _, raw := range frames {
		check(t, r.Raw([]byte(raw)), Reason(""))
		events, err := stream.Push(urp.Event{Data: []byte(raw)})
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if rewrite != nil {
				event.Data = []byte(rewrite(string(event.Data)))
			}
			r.Delivered(event.Data)
		}
	}
	check(t, stream.Replayable(), true)
	return r
}

func TestConvertedEmptyFields(t *testing.T) {
	const message = `{"type":"message","role":"assistant","phase":null,"content":[{"type":"output_text","text":"ok","annotations":[],"logprobs":null,"parsed":null}],"internal_chat_message_metadata_passthrough":{"create_time":1234,"content_token_count":1}}`
	const tool = `{"type":"function_call","call_id":"c","name":"f","namespace":null,"arguments":"{ \"x\": 1 }","parsed_arguments":null,"encrypted_function_args":null}`
	for _, tc := range []struct{ source, body, answer string }{
		{"chat_completion", `{"messages":[` + user, `{"role":"assistant","content":"ok","annotations":[],"tool_calls":[{"type":"function","id":"c","function":{"name":"f","arguments":"{ \"x\": 1 }"}}]},{"role":"tool","tool_call_id":"c","content":"yes"}`},
		{"anthropic_messages", `{"max_tokens":32,"messages":[` + user, `{"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"c","name":"f","input":{"x":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"yes"}]}`},
		{"gemini_generate_content", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}`, `{"role":"model","parts":[{"text":"ok"},{"functionCall":{"id":"c","name":"f","args":{"x":1}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c","name":"f","response":{"answer":"yes"}}}]}`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			options := urp.Options{Source: tc.source, Target: "responses", Provider: "codex", Stream: true}
			profile, ok := SourceProfile(tc.source, "")
			check(t, ok, true)
			convert := func(body string) Effective {
				t.Helper()
				wire, _, err := urp.ConvertRequest(options, []byte(body+`]}`))
				if err != nil {
					t.Fatal(err)
				}
				e, reason := Parse(wire, profile)
				check(t, reason, Reason(""))
				return e
			}
			r := convertedDelivery(t, options, convert(tc.body), nil, created("R"), done(0, message), done(1, tool), completed("R", message, tool))
			p := success(t, r, "R")
			check(t, Compare(convert(tc.body+","+tc.answer), []Proof{p}).From, 3)
			check(t, Compare(convert(tc.body+","+strings.Replace(tc.answer, `"ok"`, `"no"`, 1)), []Proof{p}).Index, -1)
		})
	}
}

func TestConvertedLossyHistory(t *testing.T) {
	for _, item := range []string{
		strings.Replace(msg, `"annotations":[]`, `"annotations":[{}]`, 1),
		strings.Replace(msg, `"annotations":[]`, `"logprobs":[{}]`, 1),
		strings.Replace(msg, `"annotations":[]`, `"parsed":{}`, 1),
		strings.Replace(msg, `"id":"m1"`, `"internal_chat_message_metadata_passthrough":{"turn_id":"other"}`, 1),
		strings.Replace(call, `"name":"f"`, `"name":"f","namespace":"other"`, 1),
		strings.Replace(call, `"name":"f"`, `"name":"f","parsed_arguments":{}`, 1),
		strings.Replace(call, `"name":"f"`, `"name":"f","encrypted_function_args":"opaque"`, 1),
		`{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"ok"}]}`,
		`{"type":"reasoning","summary":[{"type":"summary_text","text":"ok"}]}`,
	} {
		r := NewRecorder(request(t, Chat, user), "", false)
		for _, e := range []string{created("R"), done(0, item), completed("R", item)} {
			check(t, r.Raw([]byte(e)), Reason(""))
		}
		failed(t, r, "projection_unsupported")
	}
}

func TestConvertedChatReplayArguments(t *testing.T) {
	const item = `{"type":"function_call","call_id":"c","name":"f","arguments":"{ \"x\": 1, \"y\": \"a\" }"}`
	const replay = `{"type":"function_call","call_id":"c","name":"f","arguments":"{\"y\":\"\\u0061\",\"x\":1}"}`
	for _, client := range []string{"pi", "opencode", "other"} {
		t.Run(client, func(t *testing.T) {
			profile, ok := SourceProfile("chat_completion", client)
			check(t, ok, true)
			record := func(rewrite func(string) string) *Recorder {
				o := urp.Options{Source: "chat_completion", Target: "responses", Provider: "codex", Stream: true}
				return convertedDelivery(t, o, request(t, profile, user), rewrite, created("R"), done(0, item), completed("R"))
			}
			proof := success(t, record(nil), "R")
			match := func(echo string) Decision {
				return Compare(request(t, profile, user, echo, result), []Proof{proof})
			}
			check(t, match(item).From, 2)
			check(t, match(replay).Index == 0, client != "other")
			check(t, match(strings.Replace(replay, `:1}`, `:1.0}`, 1)).Index, -1)
			failed(t, record(func(s string) string { return strings.ReplaceAll(s, `: 1,`, `:1,`) }), "delivery_changed")
		})
	}
}
