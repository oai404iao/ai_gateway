package urp

import (
	"encoding/json"
	"errors"
	"testing"
)

func convertedControls(t *testing.T, source, target, body string) object {
	t.Helper()
	b, _, err := ConvertRequest(Options{Source: source, Target: target}, []byte(body))
	check(t, err)
	return decode(t, b)
}

func TestChatReasoningPrecedence(t *testing.T) {
	for _, tc := range []struct {
		body string
		want any
	}{
		{`{"messages":[],"thinking":{"type":"disabled"},"reasoning_effort":"max"}`, object{"effort": "none"}},
		{`{"messages":[],"thinking":{"type":"enabled"},"reasoning_effort":"low"}`, object{"effort": "low"}},
		{`{"messages":[],"thinking":null,"reasoning_effort":"none"}`, object{"effort": "none"}},
		{`{"messages":[],"reasoning_effort":"xhigh"}`, object{"effort": "xhigh"}},
		{`{"messages":[],"thinking":null,"reasoning_effort":null}`, nil},
		{`{"messages":[]}`, nil},
	} {
		t.Run(tc.body, func(t *testing.T) { equal(t, convertedControls(t, chat, responses, tc.body)["reasoning"], tc.want) })
	}
}

func TestChatEnabledDefaultIsReported(t *testing.T) {
	for _, body := range []string{`{"messages":[],"thinking":{"type":"enabled"}}`, `{"messages":[],"thinking":{"type":"enabled"},"reasoning_effort":"none"}`} {
		b, losses, err := ConvertRequest(Options{Source: chat, Target: responses}, []byte(body))
		check(t, err)
		equal(t, decode(t, b)["reasoning"], object{"effort": "high"})
		equal(t, len(losses), 1)
		equal(t, losses[0].Path, "/reasoning_effort")
	}
}

func TestChatControlRoundTrip(t *testing.T) {
	b, _, err := ConvertRequest(Options{Source: chat, Target: responses}, []byte(`{"messages":[],"response_format":{"type":"json_object"},"max_tokens":null,"max_completion_tokens":40,"modalities":["text"],"logprobs":false,"top_logprobs":null,"presence_penalty":0.0,"frequency_penalty":0,"safety_check":null,"title":null,"user_id":null,"reasoning_effort":"max"}`))
	check(t, err)
	m := decode(t, b)
	equal(t, m["text"], object{"format": object{"type": "json_object"}})
	equal(t, m["max_output_tokens"], json.Number("40"))
	back := convertedControls(t, responses, chat, string(b))
	equal(t, back["response_format"], object{"type": "json_object"})
	equal(t, back["reasoning_effort"], "max")
	equal(t, back["max_tokens"], json.Number("40"))
	equal(t, back["max_completion_tokens"], nil)
	unset := convertedControls(t, responses, chat, `{"input":"hi","reasoning":{"effort":null,"summary":null}}`)
	_, hasEffort := unset["reasoning_effort"]
	equal(t, hasEffort, false)
}

func TestChatMessagesThinking(t *testing.T) {
	m := convertedControls(t, chat, messages, `{"messages":[],"max_tokens":50,"thinking":{"type":"enabled"},"reasoning_effort":"max"}`)
	equal(t, m["thinking"], object{"type": "adaptive"})
	equal(t, m["output_config"], object{"effort": "max"})
	m = convertedControls(t, chat, messages, `{"messages":[],"max_tokens":50,"reasoning_effort":"none"}`)
	equal(t, m["thinking"], object{"type": "disabled"})
	equal(t, m["output_config"], nil)
	m = convertedControls(t, messages, chat, `{"messages":[],"max_tokens":50,"thinking":{"type":"adaptive","display":null},"output_config":{"effort":"low","format":null}}`)
	equal(t, m["max_tokens"], json.Number("50"))
	equal(t, m["thinking"], object{"type": "enabled"})
	equal(t, m["reasoning_effort"], "low")
}

func TestChatGeminiControls(t *testing.T) {
	m := convertedControls(t, chat, gemini, `{"messages":[],"reasoning_effort":"high","response_format":{"type":"json_object"}}`)
	equal(t, m["generationConfig"], object{"thinkingConfig": object{"thinkingLevel": "HIGH"}, "responseMimeType": "application/json"})
	m = convertedControls(t, gemini, chat, `{"contents":[],"generation_config":{"thinking_config":{"thinking_level":"LOW","include_thoughts":null},"response_mime_type":"application/json","max_output_tokens":12}}`)
	equal(t, m["reasoning_effort"], "low")
	equal(t, m["response_format"], object{"type": "json_object"})
	equal(t, m["max_tokens"], json.Number("12"))
	m = convertedControls(t, chat, gemini, `{"messages":[],"thinking":{"type":"disabled"}}`)
	equal(t, m["generationConfig"], object{"thinkingConfig": object{"thinkingBudget": json.Number("0")}})
	m = convertedControls(t, gemini, chat, `{"contents":[],"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`)
	equal(t, m["thinking"], object{"type": "disabled"})
}

func TestUnsupportedChatControls(t *testing.T) {
	for _, tc := range []struct{ from, to, body, path string }{
		{chat, responses, `{"messages":[],"safety_check":{"level":"high"}}`, "/safety_check"},
		{chat, messages, `{"messages":[],"max_tokens":20,"user_id":"u"}`, "/user_id"},
		{chat, gemini, `{"messages":[],"title":{"enabled":true}}`, "/title"},
		{chat, responses, `{"messages":[],"thinking":{"type":"invalid"}}`, "/thinking/type"},
		{chat, responses, `{"messages":[],"thinking":{"type":"enabled","budget_tokens":2000}}`, "/thinking/budget_tokens"},
		{chat, responses, `{"messages":[],"logprobs":true}`, "/logprobs"},
		{chat, gemini, `{"messages":[],"reasoning_effort":"max"}`, "/reasoning_effort"},
		{messages, chat, `{"messages":[],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":1024}}`, "/thinking/budget_tokens"},
		{responses, chat, `{"input":[],"reasoning":{"summary":"auto"}}`, "/reasoning/summary"},
		{gemini, chat, `{"contents":[],"generationConfig":{"thinkingConfig":{"thinkingBudget":1024}}}`, "/generationConfig/thinkingConfig/thinkingBudget"},
		{gemini, chat, `{"contents":[],"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`, "/generationConfig/thinkingConfig/includeThoughts"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			_, _, err := ConvertRequest(Options{Source: tc.from, Target: tc.to}, []byte(tc.body))
			var u *Unsupported
			equal(t, errors.As(err, &u), true)
			equal(t, u.Path, tc.path)
		})
	}
}

func TestFinalChatControls(t *testing.T) {
	o := Options{Source: responses, Target: chat}
	a := []byte(`{"max_tokens":20,"reasoning_effort":"none"}`)
	check(t, ValidateFinal(o, a, []byte(`{"max_completion_tokens":20,"reasoning_effort":"none"}`)))
	for _, b := range []string{
		`{"max_completion_tokens":21,"reasoning_effort":"none"}`,
		`{"reasoning_effort":"none"}`,
		`{"max_tokens":20,"max_completion_tokens":20,"reasoning_effort":"none"}`,
		`{"max_tokens":20}`,
		`{"max_tokens":20,"reasoning_effort":"none","thinking":{"type":"enabled"}}`,
	} {
		var u *Unsupported
		equal(t, errors.As(ValidateFinal(o, a, []byte(b)), &u), true)
	}
	o = Options{Source: chat, Target: responses}
	encoded := []byte(`{"reasoning":{"effort":"low"}}`)
	check(t, ValidateFinal(o, encoded, []byte(`{"reasoning":{"effort":"high"}}`)))
	for _, tc := range []struct{ to, encoded, final string }{
		{responses, string(encoded), `{}`},
		{responses, string(encoded), `{"reasoning":{"effort":"none"}}`},
		{messages, `{"thinking":{"type":"disabled"}}`, `{}`},
		{messages, `{"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}}`, `{"thinking":{"type":"adaptive"}}`},
		{gemini, `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`, `{"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`},
		{gemini, `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`, `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"THINKING_LEVEL_UNSPECIFIED"}}}`},
		{gemini, `{"generationConfig":{"responseMimeType":"application/json"}}`, `{}`},
	} {
		var u *Unsupported
		equal(t, errors.As(ValidateFinal(Options{Source: chat, Target: tc.to}, []byte(tc.encoded), []byte(tc.final)), &u), true)
	}
}
