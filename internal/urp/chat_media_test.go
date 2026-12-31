package urp

import (
	"strings"
	"testing"
)

func TestChatMediaReplay(t *testing.T) {
	const content = `[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ==","detail":"auto"}}]`
	const input = `{"max_tokens":42,"messages":[{"role":"user","content":` + content + `},{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"a","content":` + content + `}]}`
	for _, tc := range []struct{ target, fragment string }{
		{responses, `"type":"input_image"`}, {messages, `"media_type":"image/png"`}, {gemini, `"mimeType":"image/png"`},
	} {
		t.Run(tc.target, func(t *testing.T) {
			b := historyBody(t, chat, tc.target, input)
			equal(t, strings.Count(string(b), tc.fragment), 2)
			back := historyBody(t, tc.target, chat, string(b))
			equal(t, decode(t, back)["messages"], decode(t, []byte(input))["messages"])
		})
	}
}

func TestChatMediaSources(t *testing.T) {
	const input = `{"messages":[{"role":"system","content":[{"type":"image_url","image_url":{"url":"https://example.org/1","detail":"original"}}]},{"role":"user","content":[{"type":"file","file_data":"data:image/png;base64,YQ==","filename":"a.png"}]}]}`
	b, loss, err := ConvertRequest(Options{Source: chat, Target: responses}, []byte(input))
	check(t, err)
	equal(t, len(loss), 1)
	equal(t, loss[0].Path, "/messages/1/content/0/filename")
	equal(t, decode(t, b)["input"], decode(t, []byte(`{"input":[{"type":"message","role":"system","content":[{"type":"input_image","image_url":"https://example.org/1","detail":"original"}]},{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,YQ==","detail":"auto"}]}]}`))["input"])
	b = historyBody(t, messages, chat, `{"max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"http://example.org/img"}}]}]}`)
	equal(t, list(decode(t, b)["messages"])[0], decode(t, []byte(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"http://example.org/img","detail":"auto"}}]}`)))
	const named = `{"messages":[{"role":"user","content":[{"type":"file","file_data":"data:image/png;base64,YQ==","filename":"a.png"}]}]}`
	b = historyBody(t, chat, gemini, named)
	equal(t, decode(t, historyBody(t, gemini, chat, string(b)))["messages"], decode(t, []byte(named))["messages"])
}

func TestChatRejectsUnsupportedMedia(t *testing.T) {
	for _, block := range []string{`{"type":"file","file_id":"x","file_data":"data:image/png;base64,YQ=="}`, `{"type":"file","file_data":"data:application/pdf;base64,YQ=="}`, `{"type":"image_url","image_url":{"url":"file:///a"}}`, `{"type":"image_url","image_url":{"url":"data:text/plain;base64,YQ=="}}`} {
		_, _, err := ConvertRequest(Options{Source: chat, Target: responses}, []byte(`{"messages":[{"role":"user","content":[`+block+`]}]}`))
		equal(t, err != nil, true)
	}
}

func TestChatProviderFilesStayNative(t *testing.T) {
	for _, tc := range []struct{ source, target, body string }{
		{chat, responses, `{"messages":[{"role":"user","content":[{"type":"file","file_id":"file-api-img"}]}]}`},
		{responses, chat, `{"input":[{"role":"user","content":[{"type":"input_image","file_id":"file-api-img"}]}]}`},
		{messages, chat, `{"max_tokens":1,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"doc"}}]}]}`},
	} {
		_, _, err := ConvertRequest(Options{Source: tc.source, Target: tc.target}, []byte(tc.body))
		equal(t, err != nil, true)
		equal(t, string(historyBody(t, tc.source, tc.source, tc.body)), tc.body)
	}
}

func TestChatGeminiToolMedia(t *testing.T) {
	const history = `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","id":"x","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"x","name":"f","response":{"result":{"n":9007199254740993}},"parts":[{"inlineData":{"mimeType":"image/jpeg","data":"YQ=="}}]}}]}]}`
	b := historyBody(t, gemini, chat, history)
	back := historyBody(t, chat, gemini, string(b))
	equal(t, decode(t, back), decode(t, []byte(history)))
	_, _, err := ConvertRequest(Options{Source: chat, Target: gemini}, []byte(`{"messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"x","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"x","content":[{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,YQ=="}},{"type":"text","text":"after"}]}]}`))
	equal(t, err.(*Unsupported).Path, "/messages/1/content/1")
}

func TestChatGeminiAmbiguousOutput(t *testing.T) {
	const wire = `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c","name":"f","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c","name":"f","response":{"output":"ok"},"parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}}]}}]}]}`
	body, loss, err := ConvertRequest(Options{Source: gemini, Target: chat}, []byte(wire))
	check(t, err)
	equal(t, len(loss), 1)
	equal(t, loss[0].Path, "/contents/1/parts/0/functionResponse/response/output")
	equal(t, decode(t, historyBody(t, chat, gemini, string(body))), decode(t, []byte(wire)))
}
