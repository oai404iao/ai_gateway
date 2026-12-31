package urp

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestMessagesEffort(t *testing.T) {
	for _, tc := range []struct{ controls, want string }{
		{`"thinking":{"type":"disabled"},"output_config":{"effort":"max"}`, "none"},
		{`"thinking":{"type":"adaptive"},"output_config":{"effort":"none"}`, "high"},
		{`"thinking":{"type":"enabled"}`, "high"},
		{`"output_config":{"effort":"ultra"}`, "max"},
		{`"output_config":{"effort":"low"}`, "low"},
	} {
		t.Run(tc.controls, func(t *testing.T) {
			m := convertedControls(t, messages, responses, `{"messages":[],"max_tokens":64,`+tc.controls+`}`)
			equal(t, m["reasoning"], object{"effort": tc.want})
		})
	}
}

func TestMessagesBudgetAndCacheHints(t *testing.T) {
	const body = `{"messages":[],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":1024},
		"cache_control":{"type":"ephemeral"},"container":null,"mcp_servers":[],"stop_sequences":[],
		"tools":[{"type":"custom","name":"time","description":null,"input_schema":{"type":"object"},"cache_control":{"type":"ephemeral","ttl":"5m"},"defer_loading":false}],
		"tool_choice":{"type":"tool","name":"time","disable_parallel_tool_use":true}}`
	b, losses, err := ConvertRequest(Options{Source: messages, Target: chat}, []byte(body))
	check(t, err)
	m := decode(t, b)
	equal(t, m["thinking"], object{"type": "enabled"})
	equal(t, m["stop"], nil)
	equal(t, m["tools"], []any{object{"type": "function", "function": object{"name": "time", "parameters": object{"type": "object"}}}})
	equal(t, m["tool_choice"], object{"type": "function", "function": object{"name": "time"}})
	equal(t, m["parallel_tool_calls"], false)
	var paths []string
	for _, l := range losses {
		paths = append(paths, l.Path)
	}
	equal(t, paths, []string{"/cache_control", "/thinking/budget_tokens", "/tools/0/cache_control"})
}

func TestResponsesPresentationHints(t *testing.T) {
	const body = `{"input":"hi","reasoning":{"effort":"minimal","summary":"auto","context":"auto"},"text":{"format":{"type":"text"},"verbosity":"low"},
		"include":["reasoning.encrypted_content"],"conversation":null,"context_management":[],"client_metadata":null,"moderation":null,
		"prompt":null,"max_tool_calls":null,"top_logprobs":null,"stream_options":{"include_obfuscation":null}}`
	b, losses, err := ConvertRequest(Options{Source: responses, Target: messages}, []byte(body))
	check(t, err)
	m := decode(t, b)
	equal(t, m["max_tokens"], nil)
	equal(t, m["thinking"], object{"type": "adaptive"})
	equal(t, m["output_config"], object{"effort": "low"})
	equal(t, m["verbosity"], nil)
	equal(t, len(losses), 3)
	equal(t, losses[0].Path, "/include/0")
	equal(t, losses[1].Path, "/reasoning/summary")
	equal(t, losses[2].Path, "/text/verbosity")
	m = convertedControls(t, responses, chat, body)
	equal(t, m["verbosity"], "low")
	equal(t, m["reasoning_effort"], "minimal")
}

func TestGeminiGenerationRoundTrip(t *testing.T) {
	m := convertedControls(t, responses, gemini, `{"input":"go","reasoning":{"effort":"high"},"text":{"format":{"type":"json_object"}}}`)
	equal(t, m["generationConfig"], object{"thinkingConfig": object{"thinkingLevel": "HIGH"}, "responseMimeType": "application/json"})
	m = convertedControls(t, gemini, responses, `{"contents":[],"generation_config":{"thinking_config":{"thinking_level":"HIGH"},"response_mime_type":"application/json"}}`)
	equal(t, m["reasoning"], object{"effort": "high"})
	equal(t, m["text"], object{"format": object{"type": "json_object"}})
	m = convertedControls(t, messages, gemini, `{"messages":[],"thinking":{"type":"enabled","budget_tokens":1024}}`)
	equal(t, m["generationConfig"], object{"thinkingConfig": object{"thinkingBudget": json.Number("1024")}})
	m = convertedControls(t, gemini, messages, `{"contents":[],"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`)
	equal(t, m["thinking"], object{"type": "disabled"})
	m = convertedControls(t, gemini, messages, `{"contents":[],"generationConfig":{"maxOutputTokens":4096,"thinkingConfig":{"thinkingBudget":1024}}}`)
	equal(t, m["thinking"], object{"type": "enabled", "budget_tokens": json.Number("1024")})
}

func TestEmptyFunctionParameters(t *testing.T) {
	const body = `{"input":"hi","tools":[{"type":"function","name":"f","parameters":null,"description":null,"strict":null,"defer_loading":false,"allowed_callers":["direct"],"output_schema":null}],"tool_choice":"none","parallel_tool_calls":true}`
	m := convertedControls(t, responses, messages, body)
	equal(t, m["tools"], []any{object{"name": "f", "input_schema": object{"type": "object", "properties": object{}}}})
	equal(t, m["tool_choice"], object{"type": "none"})
	m = convertedControls(t, responses, chat, body)
	equal(t, m["tools"], []any{object{"type": "function", "function": object{"name": "f"}}})
	m = convertedControls(t, gemini, messages, `{"contents":[],"tools":[{"functionDeclarations":[{"name":"f","parameters":null,"parametersJsonSchema":null}]}]}`)
	equal(t, m["tools"], []any{object{"name": "f", "input_schema": object{"type": "object", "properties": object{}}}})
	m = convertedControls(t, responses, messages, `{"input":"hi","tools":[],"tool_choice":"auto","parallel_tool_calls":true}`)
	equal(t, m["tool_choice"], nil)
}

func TestRequestControlBoundaries(t *testing.T) {
	for _, tc := range []struct{ source, target, body, path string }{
		{messages, responses, `{"messages":[],"container":"c"}`, "/container"},
		{messages, responses, `{"messages":[],"output_config":{"format":{"type":"json_schema"}}}`, "/output_config/format"},
		{messages, responses, `{"messages":[],"stop_sequences":["end"]}`, "/stop_sequences"},
		{messages, responses, `{"messages":[],"tools":[{"name":"f","defer_loading":true}]}`, "/tools/0/defer_loading"},
		{messages, responses, `{"messages":[],"tools":[{"name":"f","allowed_callers":["code_execution_20250825"]}]}`, "/tools/0/allowed_callers"},
		{responses, messages, `{"input":"hi","conversation":{"id":"c"}}`, "/conversation"},
		{responses, chat, `{"input":"hi","reasoning":{"context":"current_turn"}}`, "/reasoning/context"},
		{responses, messages, `{"input":"hi","text":{"format":{"type":"json_object"}}}`, "/text/format"},
		{responses, messages, `{"input":"hi","tools":[{"type":"web_search"}]}`, "/tools/0/type"},
		{responses, messages, `{"input":"hi","include":["unknown"]}`, "/include/0"},
		{responses, messages, `{"input":"hi","new_option":null}`, "/new_option"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			_, _, err := ConvertRequest(Options{Source: tc.source, Target: tc.target}, []byte(tc.body))
			var u *Unsupported
			equal(t, errors.As(err, &u), true)
			equal(t, u.Path, tc.path)
		})
	}
}

func TestFinalReasoningWithoutChat(t *testing.T) {
	o := Options{Source: messages, Target: responses}
	b := []byte(`{"reasoning":{"effort":"high"}}`)
	check(t, ValidateFinal(o, b, []byte(`{"reasoning":{"effort":"low"}}`)))
	var u *Unsupported
	equal(t, errors.As(ValidateFinal(o, b, []byte(`{"reasoning":{"effort":"none"}}`)), &u), true)
	equal(t, u.Path, "/reasoning/effort")
	o = Options{Source: gemini, Target: messages}
	b = []byte(`{"thinking":{"type":"enabled","budget_tokens":1024}}`)
	equal(t, errors.As(ValidateFinal(o, b, []byte(`{"thinking":{"type":"enabled"}}`)), &u), true)
	equal(t, u.Path, "/thinking/budget_tokens")
}
