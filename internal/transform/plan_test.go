package transform_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

const format = "open_ai_responses"

func doc(fields string) []byte {
	return []byte(`{"version":2,"api_format":"open_ai_responses",` + fields + `}`)
}

func plan(t *testing.T, defaults, override []byte) *transform.Plan {
	t.Helper()
	p, err := transform.Compile(format, "responses", defaults, override)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHeadersComposeAndRejectDynamicHops(t *testing.T) {
	defaults := doc(`"request_headers":{"set":{"x-layer":"secret"},"remove":["x-remove"],"rename":{"x-old":"x-all"}},"response_headers":{"set":{"x-layer":"response"}}`)
	override := doc(`"request_headers":{"set":{"x-layer":"override"}},"response_headers":{"rename":{"x-layer":"x-final"}}`)
	p := plan(t, defaults, override)
	h := http.Header{"X-Old": {"a", "b"}, "X-All": {"first"}, "X-Remove": {"remove"}}
	if err := p.RequestHeaders(h); err != nil || h.Get("X-Layer") != "override" || h.Get("X-Old") != "" || h.Get("X-Remove") != "" || !slices.Equal(h.Values("X-All"), []string{"first", "a", "b"}) {
		t.Fatal(h, err)
	}
	if err := p.ResponseHeaders(h); err != nil || h.Get("X-Final") != "response" || h.Get("X-Layer") != "" {
		t.Fatal(h, err)
	}
	h.Set("Connection", "other, X-ALL")
	if err := p.RequestHeaders(h); err == nil || h.Get("X-Layer") != "" {
		t.Fatal("dynamic hop applied")
	}
	if strings.Contains(fmt.Sprintf("%v %#v", p, p), "secret") {
		t.Fatal("secret in debug")
	}
}

func TestRejectInvalidDocuments(t *testing.T) {
	for _, s := range []string{
		`"script":"secret"`, `"request_headers":{"set":{"Authorization":"secret"}}`, `"request_headers":{"rename":{"x":"Content-Encoding"}}`, `"request_headers":{"set":{"x":"a\nb"}}`, `"request_headers":{"set":{"x":"a"},"remove":["X"]}`, `"response_headers":{"remove":["set-cookie"]}`, `"response_headers":{"set":{"Proxy-Connection":"secret"}}`,
		`"request_json":[{"op":"remove","path":"/nested/model"}]`, `"request_json":[{"op":"remove","path":""}]`, `"request_json":[{"op":"remove","path":"/abc~2"}]`, `"request_json":[{"op":"replace","path":"/a","value":{"$ref":"secret"}}]`, `"request_json":[{"op":"remove","path":"/a"},{"op":"add","path":"/a/b","value":1}]`, `"request_json":[{"op":"array_remove","path":"/a","index":-1}]`, `"request_json":[{"op":"merge","path":"/a","value":{},"when":{"exists":false}}]`, `"request_json":[{"op":"add","path":"/a","value":null,"when":{"exists":true,"equals":null}}]`,
		`"sse":[{"event":"response.completed","json":[]},{"event":"response.completed","json":[]}]`, `"sse":[{"event":"chat.completion.chunk","json":[]}]`,
	} {
		if _, err := transform.Compile(format, "responses", doc(s), nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe error %v for %s", err, s)
		}
	}
	for _, path := range []string{"/usage", "/response", "/response/usage/input_tokens", "/response/status", "/response/output/0", "/response/id", "/sequence_number", "/service_tier", "/response/service_tier", "/output_index"} {
		s := fmt.Sprintf(`"sse":[{"event":"response.completed","json":[{"op":"remove","path":%q}]}]`, path)
		if _, err := transform.Compile(format, "responses", doc(s), nil); err == nil {
			t.Fatal(path)
		}
	}
	for _, input := range []string{`null`, `{} []`, `{"version":1,"api_format":"open_ai_images"}`, `{"version":1,"api_format":"open_ai_responses","request_json":[{"op":"array_append","path":"/items","value":1}]}`} {
		if _, err := transform.Compile(format, "responses", []byte(input), nil); err == nil {
			t.Fatal(input)
		}
	}
}

func TestConditionsReferencesAndArrayOps(t *testing.T) {
	p := plan(t, doc(`"request_json":[
 {"op":"array_prepend","path":"/items","value":"first","when":{"type":"array"}},
 {"op":"array_append","path":"/items","value":"last","when":{"exists":true}},
 {"op":"array_insert","path":"/items","index":1,"value":"inserted"},
 {"op":"array_remove","path":"/items","index":3},
 {"op":"merge","path":"/meta","value":{"original":{"$ref":"current"},"flag":true}},
 {"op":"replace","path":"/label","value":{"$template":"gw-{{value}}"},"when":{"equals":"tag"}},
 {"op":"add","path":"/literal","value":{"$literal":{"$ref":"current"}},"when":{"exists":false}},
 {"op":"remove","path":"/absent/field","when":{"type":"null"}}
 ]`), doc(`"request_json":[{"op":"add","path":"/meta/flag","value":false}]`))
	body := []byte(`{"items":["middle","removed"],"label":"tag","meta":{"id":9007199254740993}}`)
	want := `{"items":["first","inserted","middle","last"],"label":"gw-tag","literal":{"$ref":"current"},"meta":{"flag":false,"id":9007199254740993,"original":{"id":9007199254740993}}}`
	for i := range 12 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			out, err := p.RequestJSON(body)
			if err != nil || string(out) != want {
				t.Fatal(string(out), err)
			}
		})
	}
}

func TestRFCAndAtomicFailures(t *testing.T) {
	nop := plan(t, nil, []byte(`{}`))
	raw := []byte("not JSON")
	if out, err := nop.RequestJSON(raw); err != nil || !bytes.Equal(raw, out) {
		t.Fatal(err)
	}
	p := plan(t, []byte(`{"version":1,"api_format":"open_ai_responses","request_json":[{"op":"add","path":"/list/-","value":2},{"op":"remove","path":"/a~1b~0"}]}`), doc(`"request_json":[{"op":"add","path":"/list/0","value":0}]`))
	if out, err := p.RequestJSON([]byte(`{"list":[1],"a/b~":true}`)); err != nil || string(out) != `{"list":[0,1,2]}` {
		t.Fatal(string(out), err)
	}
	body := []byte(`{"list":[1]}`)
	if out, err := p.RequestJSON(body); err == nil || out != nil || string(body) != `{"list":[1]}` {
		t.Fatal("partial patch")
	}
	remove := doc(`"request_json":[{"op":"remove","path":"/a"}]`)
	add := doc(`"request_json":[{"op":"add","path":"/a/b","value":true}]`)
	if _, err := transform.Compile(format, "responses", remove, add); err == nil {
		t.Fatal("removed parent accepted")
	}
	if _, err := transform.Compile(format, "web_search", nil, add); err == nil {
		t.Fatal("search accepted patch")
	}
	if _, err := transform.Compile("open_ai_images", "images_edit", nil, bytes.Replace(add, []byte(format), []byte("open_ai_images"), 1)); err == nil {
		t.Fatal("multipart accepted patch")
	}
}

func TestEventRewrite(t *testing.T) {
	layer := doc(`"sse":[{"event":"response.output_text.delta","json":[{"op":"replace","path":"/delta","value":{"$template":"<{{value}}>"}}]}]`)
	p := plan(t, layer, layer)
	input := `{"type":"response.output_text.delta","delta":"hello"}`
	want := `{"delta":"<<hello>>","type":"response.output_text.delta"}`
	if out, err := p.EventJSON([]byte(input)); err != nil || string(out) != want {
		t.Fatal(string(out), err)
	}
	head := ":comment\r\nid: 4\r\nevent: response.output_text.delta\r\n"
	frame := head + "data: {\"type\":\"response.output_text.delta\",\r\ndata: \"delta\":\"hello\"}\r\n\r\n"
	if out, err := p.SSEFrame([]byte(frame)); err != nil || string(out) != head+"data: "+want+"\r\n\r\n" {
		t.Fatal(string(out), err)
	}
	for _, untouched := range []string{strings.Replace(frame, "event: response.output_text.delta", "event: other", 1), "data: [DONE]\n\n", "data: broken\n\n", "data: {\"type\":\"response.completed\"}\n\n"} {
		if out, err := p.SSEFrame([]byte(untouched)); err != nil || string(out) != untouched {
			t.Fatal(string(out), err)
		}
	}
}

func TestFormatScopeAndChatSelector(t *testing.T) {
	const chat = "open_ai_chat_completions"
	if _, err := transform.Compile(chat, "responses", nil, nil); err == nil {
		t.Fatal("cross-format operation")
	}
	p, err := transform.Compile(chat, "chat_completion", nil, []byte(`{"version":1,"api_format":"open_ai_chat_completions","sse":[{"event":"chat.completion.chunk","json":[{"op":"replace","path":"/choices/0/delta/content","value":"public"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	data := "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"old\"}}]}\n\n"
	if out, err := p.SSEFrame([]byte(data)); err != nil || !strings.Contains(string(out), "public") {
		t.Fatal(string(out), err)
	}
	named := "event: other\n" + data
	if out, err := p.SSEFrame([]byte(named)); err != nil || string(out) != named {
		t.Fatal("named chat event changed")
	}
	if _, err := p.SSEFrame(make([]byte, (8<<20)+1)); err == nil {
		t.Fatal("oversized event accepted")
	}
	if _, err := p.EventJSON([]byte(`{"object":"chat.completion.chunk","choices":[]}`)); err == nil {
		t.Fatal("missing target ignored")
	}
}

func TestGeminiChunkSelector(t *testing.T) {
	p, err := transform.CompileOperation("gemini_generate_content", nil, []byte(`{
		"version":2,"api_format":"gemini_generate_content","sse":[{"event":"generateContent.chunk","json":[
			{"op":"replace","path":"/candidates/0/content/parts/0/text","value":"public","when":{"type":"string"}},
			{"op":"add","path":"/gateway_trace","value":"proxied"}
		]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	const content = `{"candidates":[{"content":{"parts":[{"text":"old"}]},"finishReason":"STOP"}],"usageMetadata":{"totalTokenCount":17}}`
	const header = ":keep\r\nid: 3\r\n"
	const data = "data: " + content + "\r\n\r\n"
	const tail = "data: {\"usageMetadata\":{\"totalTokenCount\":18}}\n\n"
	var out bytes.Buffer
	writer := upstream.NewPresentation(&out, true)
	writer.Transform, writer.SkipStrip = p.SSEFrame, true
	for _, b := range []byte(header + data + tail) {
		if _, err := writer.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Finish(); err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(strings.Replace(header+data+tail, `"old"`, `"public"`, 1), `"usageMetadata":`, `"gateway_trace":"proxied","usageMetadata":`)
	if out.String() != want {
		t.Fatalf("rewritten stream %q, want %q", out.String(), want)
	}
	for _, frame := range []string{
		"event: ping\r\n" + data, "data: {\"type\":\"error\",\"candidates\":[]}\n\n",
		"data: {\"error\":{\"code\":429},\"usageMetadata\":{}}\n\n", "data: {\"ping\":true}\n\n", "data: [DONE]\n\n",
	} {
		if got, err := p.SSEFrame([]byte(frame)); err != nil || string(got) != frame {
			t.Fatalf("unexpected change to %q: %q, %v", frame, got, err)
		}
	}
}

func TestRecoveryAndCurrent(t *testing.T) {
	remove := doc(`"request_json":[{"op":"remove","path":"/object"}]`)
	restore := doc(`"request_json":[{"op":"add","path":"/object","value":{"$template":"constant"}}]`)
	p := plan(t, remove, restore)
	if out, err := p.RequestJSON([]byte(`{"object":null}`)); err != nil || string(out) != `{"object":"constant"}` {
		t.Fatal(string(out), err)
	}
	p = plan(t, nil, doc(`"request_json":[{"op":"array_append","path":"/items","value":{"$ref":"current"}},{"op":"replace","path":"/meta","value":{"$template":"{{value}}"}}]`))
	if out, err := p.RequestJSON([]byte(`{"items":[1,2],"meta":{"a":"<x>"}}`)); err != nil || string(out) != `{"items":[1,2,[1,2]],"meta":"{\"a\":\"<x>\"}"}` {
		t.Fatal(string(out), err)
	}
}

func TestChannelCannotChangeRequestControls(t *testing.T) {
	for _, field := range []string{
		`"request_json":[{"op":"add","path":"/previous_response_id","value":"r"}]`,
		`"request_json":[{"op":"remove","path":"/service_tier"}]`,
		`"request_json":[{"op":"replace","path":"/StReAm","value":false}]`,
		`"request_json":[{"op":"add","path":"/type","value":"response.interrupt"}]`,
		`"request_headers":{"set":{"OpenAI-Service-Tier":"priority"}}`,
		`"request_headers":{"rename":{"X-Source":"x-API-key"}}`,
		`"request_headers":{"remove":["X-Codex-Routing-Hint"]}`,
		`"request_headers":{"set":{"X-Forwarded-Host":"elsewhere"}}`,
	} {
		if _, err := transform.Compile(format, "responses-ws", nil, doc(field)); err == nil {
			t.Errorf("accepted %s", field)
		}
	}
}

func TestChannelKeepsRequestControls(t *testing.T) {
	p := plan(t,
		doc(`"request_json":[{"op":"add","path":"/instructions","value":"short"},{"op":"add","path":"/reasoning","value":{"effort":"low"}}]`),
		doc(`"request_json":[{"op":"add","path":"/temperature","value":0.5}]`))
	out, err := p.RequestJSON([]byte(`{"model":"wire","previous_response_id":"prior","stream":true,"service_tier":"default"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model": "wire", "previous_response_id": "prior", "stream": true, "service_tier": "default",
		"instructions": "short", "reasoning": map[string]any{"effort": "low"}, "temperature": 0.5,
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(string(out), err)
	}
}
