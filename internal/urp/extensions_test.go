package urp

import (
	"encoding/json"
	"testing"
)

func TestConversationControls(t *testing.T) {
	for _, controls := range []string{
		`"safety_check":{"level":"high"},"title":{"enabled":true}`,
		`"safety_check":{"level":"low"},"title":{"enabled":false}`,
	} {
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],` + controls + `}`)
		want := decode(t, body)
		for _, o := range []Options{{Source: chat, Target: responses}, {Source: responses, Target: messages}, {Source: messages, Target: chat}} {
			b, losses, err := ConvertRequest(o, body)
			check(t, err)
			equal(t, len(losses), 0)
			got := decode(t, b)
			equal(t, got["safety_check"], want["safety_check"])
			equal(t, got["title"], want["title"])
			body = b
		}
	}
}

func TestConversationDefaults(t *testing.T) {
	for _, o := range []Options{{Source: messages, Target: gemini}, {Source: messages, Target: responses, Provider: "codex", Stream: true}} {
		b, losses, err := ConvertRequest(o, []byte(`{"messages":[{"role":"user","content":"hi"}],"safety_check":{"level":"low"},"title":{"enabled":false}}`))
		check(t, err)
		got := decode(t, b)
		_, safety := got["safety_check"]
		_, title := got["title"]
		equal(t, safety || title, false)
		equal(t, len(losses), 2)
		equal(t, losses[0].Path, "/safety_check")
		equal(t, losses[1].Path, "/title")
	}
}

func TestConversationFinalConstraints(t *testing.T) {
	for _, tc := range []struct{ control, path string }{
		{`{"safety_check":{"level":"high"}}`, "/safety_check"},
		{`{"title":{"enabled":true}}`, "/title"},
	} {
		o := Options{Source: messages, Target: responses}
		err := ValidateFinal(o, []byte(tc.control), []byte("{}"))
		equal(t, err != nil, true)
		equal(t, err.(*Unsupported).Path, tc.path)
		for _, target := range []Options{{Source: messages, Target: gemini}, {Source: messages, Target: responses, Provider: "codex", Stream: true}} {
			err = ValidateFinal(target, []byte("{}"), []byte(tc.control))
			equal(t, err != nil, true)
			equal(t, err.(*Unsupported).Path, tc.path)
		}
	}
}

func TestConversationTitleRoundTrip(t *testing.T) {
	const reply = `{"choices":[{"message":{"role":"assistant","title":"天气","content":"晴"},"finish_reason":"stop"}]}`
	m, err := ConvertResponse(Options{Source: messages, Target: chat}, []byte(reply))
	check(t, err)
	equal(t, decode(t, m)["title"], "天气")
	r, err := ConvertResponse(Options{Source: responses, Target: messages}, m)
	check(t, err)
	equal(t, decode(t, r)["title"], "天气")
	c, err := ConvertResponse(Options{Source: chat, Target: responses}, r)
	check(t, err)
	equal(t, choice(t, c)["message"], choice(t, []byte(reply))["message"])
}

func TestConversationHistory(t *testing.T) {
	o := Options{Source: chat, Target: responses}
	b, losses, err := ConvertRequest(o, []byte(`{"messages":[{"role":"assistant","content":"晴","title":"天气"},{"role":"user","content":"明天呢"}],"title":null,"safety_check":null}`))
	check(t, err)
	got := decode(t, b)
	_, title := got["title"]
	_, safety := got["safety_check"]
	equal(t, safety || title, false)
	equal(t, len(losses), 1)
	equal(t, losses[0].Path, "/messages/0/title")
	equal(t, obj(list(got["input"])[0])["content"], []any{object{"type": "output_text", "text": "晴"}})
}

func TestConversationTitleStream(t *testing.T) {
	r := NewStream(Options{Source: responses, Target: chat})
	push(t, r, `{"choices":[{"delta":{"content":"晴","title":null}}]}`)
	push(t, r, `{"choices":[{"delta":{"title":"天气"},"finish_reason":"length"}]}`)
	push(t, r, `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	end := push(t, r, "[DONE]")
	last := end[len(end)-1]
	equal(t, last.Name, "response.incomplete")
	equal(t, obj(decode(t, last.Data)["response"])["title"], "天气")

	m := NewStream(Options{Source: messages, Target: responses})
	events := push(t, m, string(last.Data))
	delta := events[len(events)-2]
	equal(t, delta.Name, "message_delta")
	equal(t, decode(t, delta.Data)["delta"], object{"stop_reason": "max_tokens", "stop_sequence": nil, "title": "天气"})

	c := NewStream(Options{Source: chat, Target: messages})
	push(t, c, `{"type":"message_start","message":{}}`)
	push(t, c, string(delta.Data))
	end = push(t, c, `{"type":"message_stop"}`)
	equal(t, choice(t, end[0].Data)["delta"], object{"title": "天气"})
	equal(t, choice(t, end[0].Data)["finish_reason"], "length")
	equal(t, obj(decode(t, end[0].Data)["usage"])["completion_tokens"], json.Number("1"))
}
