package relay_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/relay"
)

func geminiBridge(t *testing.T, p *continuationPeer) (*relay.Service, string) {
	t.Helper()
	s, url := p.serve(t, "auto")
	publishChange(t, s, strings.ReplaceAll(chatToResponses, "chat_completion", "gemini_generate_content"))
	return s, strings.TrimSuffix(url, "/v1/responses") + "/v1beta/models/client-model:streamGenerateContent?alt=sse"
}

func geminiUser(text string) string {
	return fmt.Sprintf(`{"role":"user","parts":[{"text":%q}]}`, text)
}

func geminiTurn(contents ...string) string {
	return `{"contents":[` + strings.Join(contents, ",") + `]}`
}

func geminiReply(t *testing.T, url, req, id, want string) string {
	t.Helper()
	body, h := continuationPOST(t, url, req, 200)
	if !strings.Contains(h.Get("Content-Type"), "text/event-stream") || h.Get("X-Codex-Turn-State") != "state-"+id || !strings.Contains(body, `"finishReason":"STOP"`) || !strings.Contains(body, `"responseId":"`+id+`"`) {
		t.Fatalf("turn %s: headers=%v body=%s", id, h, body)
	}
	var event struct {
		Candidates []struct{ Content json.RawMessage }
	}
	first, _, _ := strings.Cut(body, "\n")
	check(t, json.Unmarshal([]byte(strings.TrimPrefix(first, "data: ")), &event))
	if len(event.Candidates) != 1 || !strings.Contains(string(event.Candidates[0].Content), want) {
		t.Fatalf("expected %q in delivered part: %s", want, body)
	}
	return string(event.Candidates[0].Content)
}

func TestContinuationGeminiThreeTurns(t *testing.T) {
	questions := []string{"Remember Acorn", "What tree?", "Which seed?"}
	answers := []string{"Acorn", "oak", "Acorn grows into oak"}
	p := &continuationPeer{handle: func(turn int, b []byte) []string {
		var msg struct {
			Type   string
			Parent string `json:"previous_response_id"`
			Input  []json.RawMessage
		}
		if json.Unmarshal(b, &msg) != nil || msg.Type != "response.create" || msg.Parent != []string{"", "R1", "R2"}[turn-1] || len(msg.Input) != 1 || !strings.Contains(string(msg.Input[0]), questions[turn-1]) {
			t.Errorf("turn %d: %s", turn, b)
			return nil
		}
		return textEvents(fmt.Sprintf("R%d", turn), []string{"null", `"R1"`, `"R2"`}[turn-1], answers[turn-1])
	}}
	s, url := geminiBridge(t, p)
	var history []string
	for i, question := range questions {
		history = append(history, geminiUser(question))
		reply := geminiReply(t, url, geminiTurn(history...), fmt.Sprintf("R%d", i+1), answers[i])
		history = append(history, reply)
	}
	checkTurnSettlements(t, s, p)
}

func TestContinuationGeminiToolThreeTurns(t *testing.T) {
	p := threeTurnPeer(t)
	s, url := geminiBridge(t, p)
	turn := func(contents ...string) string {
		return `{"tools":[{"functionDeclarations":[{"name":"lookup","parameters":{"type":"OBJECT","properties":{}}}]}],"contents":[` + strings.Join(contents, ",") + `]}`
	}
	first := geminiUser("Use lookup to remember Acorn")
	call := geminiReply(t, url, turn(first), "R1", `"id":"call_1"`)
	const result = `{"role":"user","parts":[{"functionResponse":{"id":"call_1","name":"lookup","response":{"tree":"oak"}}}]}`
	reply := geminiReply(t, url, turn(first, call, result), "R2", "oak")
	geminiReply(t, url, turn(first, call, result, reply, geminiUser("Which seed?")), "R3", "Acorn grows into oak")
	checkTurnSettlements(t, s, p)
}

func TestContinuationGeminiSyntheticCallStaysHTTP(t *testing.T) {
	p := &continuationPeer{httpReply: replyHTTP}
	s, url := geminiBridge(t, p)
	const call = `{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{}}}]}`
	const result = `{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"tree":"oak"}}}]}`
	continuationPOST(t, url, geminiTurn(geminiUser("lookup"), call, result), 200)
	p.counts(t, 0, 0, 1)
	if s.Load().Continuation.Idle != 0 {
		t.Fatal("published a synthetic ID")
	}
}

func TestContinuationGeminiScriptChangesHistory(t *testing.T) {
	p := &continuationPeer{handle: func(turn int, b []byte) []string {
		if strings.Contains(string(b), "previous_response_id") || turn == 2 && !strings.Contains(string(b), "new.site") {
			t.Errorf("turn %d: %s", turn, b)
		}
		return textEvents(fmt.Sprintf("R%d", turn), "null", "old.example")
	}}
	s, url := geminiBridge(t, p)
	publishChange(t, s, continuationReplaceScript)
	start := geminiUser("What site?")
	reply := geminiReply(t, url, geminiTurn(start), "R1", "new.site")
	if s.Load().Continuation.Idle != 0 {
		t.Fatal("published a rewritten response")
	}
	geminiReply(t, url, geminiTurn(start, reply, geminiUser("Why?")), "R2", "new.site")
	p.counts(t, 2, 2, 0)
}
