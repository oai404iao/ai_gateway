package pipeline_test

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/pipeline"
	"github.com/oai404iao/ai_gateway/internal/quickjs"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/urp"
)

func script(t *testing.T, source string) pipeline.Plan {
	t.Helper()
	bindings := []quickjs.Binding{{Source: source, SDKVersion: 1, ScriptID: "test", Version: 1}}
	check(t, quickjs.Prepare(t.Context(), bindings))
	return pipeline.Plan{Options: urp.Options{Source: "responses", Target: "responses", Stream: true}, Scripts: bindings}
}
func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func replacedStream(t *testing.T, source, target string, frames ...string) string {
	t.Helper()
	p := script(t, `transform({replace:{"old.example":"NEW"}})`)
	p.Options.Source, p.Options.Target = source, target
	var out bytes.Buffer
	w := p.Presentation(t.Context(), &out, true, 200)
	defer w.Close()
	for _, frame := range frames {
		_, err := io.WriteString(w, "data: "+frame+"\n\n")
		check(t, err)
	}
	check(t, w.Finish())
	check(t, w.ScriptError)
	return out.String()
}

func checkStreamOrder(t *testing.T, stream string, want ...string) {
	t.Helper()
	rest := stream
	for _, part := range want {
		var found bool
		_, rest, found = strings.Cut(rest, part)
		if !found {
			t.Fatalf("want %q in order, got:\n%s", want, stream)
		}
	}
}

func checkToolMessage(t *testing.T, stream, want string) {
	t.Helper()
	first, rest, _ := strings.Cut(stream, "event: content_block_stop")
	var text strings.Builder
	for _, frame := range strings.Split(first, "\ndata: ")[1:] {
		var event struct{ Delta struct{ Text string } }
		check(t, json.NewDecoder(strings.NewReader(frame)).Decode(&event))
		text.WriteString(event.Delta.Text)
	}
	if text.String() != want {
		t.Fatalf("want %q before tool, got:\n%s", want, stream)
	}
	checkStreamOrder(t, rest, `"id":"c1"`, `"partial_json":"{}"`, `"stop_reason":"tool_use"`, "event: message_stop")
}

func TestReplaceBeforeChatTool(t *testing.T) {
	for _, tc := range []struct{ content, want string }{
		{"", "Aold"},
		{`"content":".exampleBold",`, "ANEWBold"},
	} {
		stream := replacedStream(t, "anthropic_messages", "chat_completion",
			`{"choices":[{"delta":{"content":"Aold"}}]}`,
			`{"choices":[{"delta":{`+tc.content+`"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"find","arguments":"{}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`, `[DONE]`)
		checkToolMessage(t, stream, tc.want)
	}
}

func TestReplaceGeminiPartsInOrder(t *testing.T) {
	stream := replacedStream(t, "anthropic_messages", "gemini_generate_content",
		`{"candidates":[{"content":{"parts":[{"text":"Aold"},{"text":"Bold.ex"}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"text":"ampleCold"}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"id":"c1","name":"find","args":{}}}]},"finishReason":"STOP"}]}`)
	checkToolMessage(t, stream, "AoldBNEWCold")
}

func TestReplaceKeepsGeminiPartsSeparateBeforeTool(t *testing.T) {
	stream := replacedStream(t, "anthropic_messages", "gemini_generate_content",
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"old"},{"text":".example"},{"functionCall":{"id":"c1","name":"find","args":{}}}]},"finishReason":"STOP"}]}`)
	checkToolMessage(t, stream, "old.example")
}

func TestReplaceStopsAtGeminiFunction(t *testing.T) {
	stream := replacedStream(t, "gemini_generate_content", "gemini_generate_content",
		`{"candidates":[{"content":{"parts":[{"text":"Aold"},{"functionCall":{"name":"find","args":{}}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"text":".example old.example"}]},"finishReason":"STOP"}]}`)
	checkStreamOrder(t, stream, `"text":"Aold"`, `"functionCall"`, `"text":".example NEW"`, `"finishReason":"STOP"`)
}

func TestNativeSnapshotsReuseDeliveredTextAndFlushBeforeDone(t *testing.T) {
	p := script(t, `transform({replace:{"old.example":"new.site"},text(s,n,ctx){ctx.state.n=(ctx.state.n??0)+1;return ctx.state.n+":"+s}})`)
	var out bytes.Buffer
	w := p.Presentation(t.Context(), &out, true, 200)
	defer w.Close()
	for _, e := range []string{
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"old.ex"}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":1,"delta":"old"}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"ample"}`,
		`{"type":"response.output_text.done","output_index":0,"content_index":0,"text":"old.example"}`,
		`{"type":"response.output_text.done","output_index":0,"content_index":1,"text":"old"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","content":[{"type":"output_text","text":"old.example"},{"type":"output_text","text":"old"}]}}`,
		`{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"old.example"},{"type":"output_text","text":"old"}]}],"usage":{"attribution":{},"input_tokens":9007199254740993}}}`,
	} {
		for _, b := range []byte("data: " + e + "\r\n\r\n") {
			_, err := w.Write([]byte{b})
			check(t, err)
		}
	}
	check(t, w.Finish())
	got := out.String()
	if strings.Count(got, "1:new.site") != 4 || strings.Count(got, "2:old") != 4 || strings.Contains(got, "attribution") || !strings.Contains(got, "9007199254740993") || strings.Index(got, `"delta":"2:old"`) > strings.Index(got, `"text":"2:old"`) || w.Replayable() {
		t.Fatal(got)
	}
}

func TestEventDSLBeforeTextAndFailedHookPreservesPendingTail(t *testing.T) {
	p := script(t, `transform({replace:{"old.example":"new"},text(s){if(s.includes("fail"))throw Error("stop");return s.toUpperCase()}})`)
	plan, err := transform.CompileOperation("responses", nil, []byte(`{"version":2,"api_format":"open_ai_responses","sse":[{"event":"response.output_text.delta","json":[{"op":"replace","path":"/delta","when":{"equals":"begin"},"value":"start old.ex"}]}]}`))
	check(t, err)
	p.DSL = plan
	var out bytes.Buffer
	w := p.Presentation(t.Context(), &out, true, 200)
	defer w.Close()
	for _, e := range []string{`{"type":"response.output_text.delta","delta":"begin"}`, `{"type":"response.output_text.delta","delta":"fail"}`, `{"type":"response.output_text.delta","delta":"end"}`, `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"beginfailend"}]}]}}`} {
		_, err = io.WriteString(w, "data: "+e+"\n\n")
		check(t, err)
	}
	check(t, w.Finish())
	got := out.String()
	if w.ScriptError == nil || w.Replayable() || !strings.Contains(got, `"delta":"old.exfail"`) || !strings.Contains(got, `"text":"START old.exfailend"`) {
		t.Fatalf("%v: %s", w.ScriptError, got)
	}
}

func TestNativeJSONOnlyTouchesOrdinaryText(t *testing.T) {
	p := script(t, `transform({text(s){return s.toUpperCase()}})`)
	p.Options.Stream = false
	var out bytes.Buffer
	w := p.Presentation(t.Context(), &out, false, 200)
	defer w.Close()
	_, err := io.WriteString(w, `{"output":[{"type":"message","content":[{"type":"output_text","text":"hello"},{"type":"refusal","refusal":"no"}]},{"type":"function_call","arguments":"hello"},{"type":"reasoning","encrypted_content":"hi"}]}`)
	check(t, err)
	check(t, w.Finish())
	got := out.String()
	if !strings.Contains(got, `"text":"HELLO"`) || !strings.Contains(got, `"refusal":"no"`) || !strings.Contains(got, `"arguments":"hello"`) || !strings.Contains(got, `"encrypted_content":"hi"`) {
		t.Fatal(got)
	}
}

func TestSnapshotCompletesPartialDeltaOnce(t *testing.T) {
	p := script(t, `transform({text(s){return s.toUpperCase()}})`)
	var out bytes.Buffer
	w := p.Presentation(t.Context(), &out, true, 200)
	defer w.Close()
	for _, e := range []string{`{"type":"response.output_text.delta","delta":"hel"}`, `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}}`} {
		_, err := io.WriteString(w, "data: "+e+"\n\n")
		check(t, err)
	}
	check(t, w.Finish())
	got := out.String()
	if strings.Count(got, `"delta":"LO"`) != 1 || !strings.Contains(got, `"text":"HELLO"`) {
		t.Fatal(got)
	}
}
