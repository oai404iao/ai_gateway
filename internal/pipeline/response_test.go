package pipeline_test

import (
	"bytes"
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
