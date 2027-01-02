package relay_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	clientReasoning = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"ciphertext"}`
	wireReasoning   = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"ciphertext","status":"completed"}`
	wireArguments   = `"{ \"seed\": \"\\u0041corn\" }"`
	jsArguments     = `"{\"seed\":\"Acorn\"}"`
)

func sequencedMetadata(events []string) []string {
	// codex-rs/core/tests/common/responses.rs: ev_model_verification_metadata.
	metadata := `{"type":"response.metadata","response_id":"R1","metadata":{"openai_verification_recommendation":[]}}`
	events = slices.Insert(events, 2, metadata)
	for i := 1; i < len(events); i++ {
		events[i] = fmt.Sprintf(`{"sequence_number":%d,%s`, i-1, events[i][1:])
	}
	return events
}

func TestContinuationSequencedMetadata(t *testing.T) {
	p := &continuationPeer{handle: func(_ int, _ []byte) []string {
		return sequencedMetadata(textEvents("R1", "null", "oak"))
	}}
	s, url := p.serve(t, "auto")
	got, _ := continuationPOST(t, url, nativeTurn(firstQuestion), 200)
	if !strings.Contains(got, "response.completed") || strings.Contains(got, "response.metadata") || s.Load().Continuation.Idle != 1 {
		t.Fatalf("numbered control frame: %+v\n%s", s.Load().Continuation, got)
	}
}

func clientToolEvents() []string {
	call := strings.Replace(functionCall, `"{}"`, wireArguments, 1)
	return sequencedMetadata([]string{
		`{"type":"codex.response.metadata","headers":{"x-codex-turn-state":"state-R1"}}`,
		`{"type":"response.created","response":{"id":"R1","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + wireReasoning + `}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":` + wireArguments + `}`,
		`{"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_1","arguments":` + wireArguments + `}`,
		`{"type":"response.output_item.done","output_index":1,"item":` + call + `}`,
		`{"type":"response.completed","response":{"id":"R1","status":"completed","output":[],"usage":{"input_tokens":4,"output_tokens":1}}}`,
	})
}

func replayRequest(t *testing.T, url, client string, turn int, items string) *http.Request {
	t.Helper()
	metadata := ""
	headers := make(http.Header)
	switch client {
	case "Codex":
		if turn == 2 {
			turn = 1
			headers.Set("X-Codex-Turn-State", "state-R1")
		}
		window := codexRealThread + ":0"
		meta := fmt.Sprintf(`{"session_id":%q,"thread_id":%q,"window_id":%q,"turn_id":"turn-%d","root_turn_id":"turn-%d","turn_started_at_unix_ms":%d,"request_kind":"turn"}`, codexRealSession, codexRealThread, window, turn, turn, 1700000000123+turn)
		metadata = fmt.Sprintf(`"client_metadata":{"session_id":%q,"thread_id":%q,"x-codex-window-id":%q,"turn_id":"turn-%d","root_turn_id":"turn-%d","x-codex-turn-metadata":%q},`, codexRealSession, codexRealThread, window, turn, turn, meta)
		headers.Set("User-Agent", "codex_cli_rs/1.0")
		headers.Set("Session-Id", codexRealSession)
		headers.Set("Thread-Id", codexRealThread)
		headers.Set("X-Client-Request-Id", codexRealThread)
		headers.Set("X-Codex-Window-Id", window)
		headers.Set("X-Codex-Turn-Metadata", meta)
	case "OpenCode":
		headers.Set("User-Agent", "opencode/2.7.0")
		for _, name := range []string{"X-Opencode-Session-Id", "X-Session-Id", "X-Session-Affinity", "X-Opencode-Session"} {
			headers.Set(name, "ses_acorn")
		}
	case "Pi":
		headers.Set("User-Agent", "pi/1.12.0")
		headers.Set("Session-Id", "acorn-session")
		headers.Set("X-Client-Request-Id", "acorn-session")
	}
	body := `{"model":"client-model","stream":true,"store":false,"include":["reasoning.encrypted_content"],` + metadata + toolDefinition + `,"input":[` + items + `]}`
	req := continuationRequest(t, t.Context(), url, body)
	req.Header.Del("Session-Id")
	for k, v := range headers {
		req.Header[k] = v
	}
	return req
}

func TestContinuationClientThreeTurns(t *testing.T) {
	const annotations = `,"annotations":[]`
	const display = annotations + `,"logprobs":[]`
	for _, tc := range []struct{ name, reasoning, arguments, fields string }{
		{"Codex", clientReasoning, wireArguments, display},
		{"OpenCode", clientReasoning, jsArguments, ""},
		{"Pi", wireReasoning, jsArguments, annotations},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := func(text string) string {
				prefix := `"type":"message",`
				if tc.name == "Pi" {
					prefix = ""
				}
				return fmt.Sprintf(`{%s"role":"user","content":[{"type":"input_text","text":%q}]}`, prefix, text)
			}
			answer := strings.Replace(messageItem("R2", "oak"), `"role"`, `"phase":"final_answer","role"`, 1)
			answerEvents := textEvents("R2", `"R1"`, "oak")
			for i, e := range answerEvents {
				if tc.name == "Codex" {
					e = strings.Replace(e, `"previous_response_id":"R1",`, "", 1)
				}
				answerEvents[i] = strings.Replace(e, messageItem("R2", "oak"), strings.Replace(answer, annotations, display, 1), 1)
			}
			call := strings.Replace(functionCall, `"{}"`, tc.arguments, 1)
			first := user("Use lookup to remember Acorn")
			second := strings.Join([]string{first, tc.reasoning, call, toolOutput}, ",")
			third := strings.Join([]string{second, strings.Replace(answer, annotations, tc.fields, 1), user("Which seed?")}, ",")
			last := messageItem("R3", "Acorn")
			if tc.name == "OpenCode" {
				last = strings.Replace(last, annotations, "", 1)
			}
			changed := strings.Replace(third, "ciphertext", "changed", 1) + "," + last + "," + user("Why?")
			steps := []struct {
				full, sent, parent, text string
				events                   []string
			}{
				{first, first, "", "ciphertext", clientToolEvents()},
				{second, toolOutput, "R1", "oak", answerEvents},
				{third, user("Which seed?"), "R2", "Acorn", textEvents("R3", `"R2"`, "Acorn")},
				{changed, changed, "", "new history", textEvents("R4", "null", "new history")},
			}
			p := &continuationPeer{handle: func(turn int, b []byte) []string {
				var frame struct {
					Type   string
					Parent string            `json:"previous_response_id"`
					Meta   map[string]string `json:"client_metadata"`
					Input  []any
				}
				step := steps[turn-1]
				var want []any
				if json.Unmarshal([]byte("["+step.sent+"]"), &want) != nil || json.Unmarshal(b, &frame) != nil ||
					frame.Type != "response.create" || frame.Parent != step.parent || !reflect.DeepEqual(frame.Input, want) {
					t.Errorf("turn %d: want parent=%q input=%s, got %+v", turn, step.parent, step.sent, frame)
					return nil
				}
				if tc.name == "Codex" && turn == 3 {
					var nested struct {
						Root string `json:"root_turn_id"`
					}
					if frame.Meta["root_turn_id"] != "turn-3" || json.Unmarshal([]byte(frame.Meta["x-codex-turn-metadata"]), &nested) != nil || nested.Root != "turn-3" {
						t.Errorf("lost current root on delta: %+v", frame.Meta)
					}
				}
				return step.events
			}}
			s, url := p.serve(t, "auto")
			for i, step := range steps {
				res, err := http.DefaultClient.Do(replayRequest(t, url, tc.name, i+1, step.full))
				check(t, err)
				data, err := io.ReadAll(res.Body)
				res.Body.Close()
				check(t, err)
				body := string(data)
				if res.StatusCode != 200 || !strings.Contains(body, step.text) || !strings.Contains(body, "response.completed") || strings.Contains(body, `"previous_response_id":"R`) {
					t.Fatalf("turn %d: %+v\n%s", i+1, s.Load().Continuation, data)
				}
				if i == 2 {
					checkTurnSettlements(t, s, p)
					if s.Load().Continuation.Idle != 1 {
						t.Fatalf("no reusable R3: %+v", s.Load().Continuation)
					}
				}
			}
			p.counts(t, 2, 4, 0)
		})
	}
}
