package relay_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/relay"
)

func messagesBridge(t *testing.T, p *continuationPeer) (*relay.Service, string) {
	t.Helper()
	s, url := p.serve(t, "auto")
	publishChange(t, s, strings.ReplaceAll(chatToResponses, "chat_completion", "anthropic_messages"))
	return s, strings.TrimSuffix(url, "/responses") + "/messages"
}

func messagesReply(t *testing.T, url, id, want string, history ...string) string {
	t.Helper()
	body := fmt.Sprintf(`{"model":"client-model","stream":true,"max_tokens":%d,"tools":[{"name":"lookup","input_schema":{"type":"object","properties":{}}}],"messages":[%s]}`, 64*len(history), strings.Join(history, ","))
	req := continuationRequest(t, t.Context(), url, body)
	req.Header.Del("Session-Id")
	req.Header.Set("X-Claude-Code-Session-Id", "acorn-session")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	check(t, err)
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") || res.Header.Get("X-Codex-Turn-State") != "state-"+id {
		t.Fatalf("turn %s: %s %v %s", id, res.Status, res.Header, data)
	}
	var block map[string]any
	var text, args, last string
	for frame := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n\n") {
		name, payload, _ := strings.Cut(frame, "\ndata: ")
		var e struct {
			Type  string
			Block map[string]any `json:"content_block"`
			Delta struct {
				Text string
				JSON string `json:"partial_json"`
			}
		}
		check(t, json.Unmarshal([]byte(payload), &e))
		if name != "event: "+e.Type {
			t.Fatalf("unexpected event: %s", frame)
		}
		last = e.Type
		switch e.Type {
		case "content_block_start":
			block = e.Block
		case "content_block_delta":
			text += e.Delta.Text
			args += e.Delta.JSON
		}
	}
	switch block["type"] {
	case "text":
		block["text"] = text
	case "tool_use":
		dec := json.NewDecoder(strings.NewReader(args))
		dec.UseNumber()
		var input map[string]any
		check(t, dec.Decode(&input))
		block["input"] = input
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	check(t, enc.Encode(block))
	content := strings.TrimSpace(buf.String())
	if last != "message_stop" || content != want {
		t.Fatalf("turn %s: expected %s, got %s", id, want, data)
	}
	return `{"role":"assistant","content":[` + content + `]}`
}

func TestContinuationMessagesThreeTurns(t *testing.T) {
	p := threeTurnPeer(t)
	handle := p.handle
	p.handle = func(turn int, b []byte) []string {
		if strings.Contains(string(b), `"max_tokens"`) || strings.Contains(string(b), `"max_output_tokens"`) {
			t.Errorf("limit leaked to Codex: %s", b)
		}
		events := handle(turn, b)
		for i, e := range events {
			events[i] = strings.ReplaceAll(e, `"{}"`, `"{ \"seed\": \"Acorn\", \"filter\": \"a < b && b > c\" }"`)
		}
		return events
	}
	s, url := messagesBridge(t, p)
	call := messagesReply(t, url, "R1", `{"id":"call_1","input":{"filter":"a < b && b > c","seed":"Acorn"},"name":"lookup","type":"tool_use"}`, firstQuestion)
	const result = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"oak"}]}`
	reply := messagesReply(t, url, "R2", `{"text":"oak","type":"text"}`, firstQuestion, call, result)
	messagesReply(t, url, "R3", `{"text":"Acorn grows into oak","type":"text"}`, firstQuestion, call, result, reply, lastQuestion)
	checkTurnSettlements(t, s, p)
}

func TestContinuationMessagesScriptChangesHistory(t *testing.T) {
	p := &continuationPeer{handle: func(turn int, b []byte) []string {
		var msg struct{ Input []json.RawMessage }
		if json.Unmarshal(b, &msg) != nil || strings.Contains(string(b), "previous_response_id") ||
			turn == 2 && (len(msg.Input) != 3 || !strings.Contains(string(msg.Input[1]), `"text":"new.site"`)) {
			t.Errorf("turn %d: %s", turn, b)
		}
		return textEvents(fmt.Sprintf("R%d", turn), "null", "old.example")
	}}
	s, url := messagesBridge(t, p)
	publishChange(t, s, continuationReplaceScript)
	const question = `{"role":"user","content":"What site?"}`
	const changed = `{"text":"new.site","type":"text"}`
	reply := messagesReply(t, url, "R1", changed, question)
	if s.Load().Continuation.Idle != 0 {
		t.Fatal("published a rewritten response")
	}
	messagesReply(t, url, "R2", changed, question, reply, `{"role":"user","content":"Why?"}`)
	p.counts(t, 2, 2, 0)
}
