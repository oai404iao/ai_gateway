package relay_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestContinuationDecisionAndProofFailure(t *testing.T) {
	const reasoning = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"first"}`
	p := &continuationPeer{httpReply: replyHTTP, handle: func(turn int, frame []byte) []string {
		if bytes.Contains(frame, []byte(`"previous_response_id"`)) {
			t.Errorf("unexpected continuation: %s", frame)
		}
		if turn == 1 {
			events := turnEvents("R1", `null`, reasoning)
			events[len(events)-1] = strings.Replace(events[len(events)-1], `"first"`, `"changed"`, 1)
			return events
		}
		return textEvents("R2", `null`, "ok")
	}}
	s, url := p.serve(t, "auto")
	var debug bytes.Buffer
	s.ProxyLog = slog.New(slog.NewTextHandler(&debug, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, body := range []string{
		nativeTurn(firstQuestion),
		nativeTurn(firstQuestion),
		nativeTurn(lastQuestion, messageItem("R2", "ok"), firstQuestion),
		strings.Replace(nativeTurn(firstQuestion), `"stream":true`, `"ignored":0,"\u0069gnored":1,"stream":true`, 1),
	} {
		got, _ := continuationPOST(t, url, body, 200)
		if !strings.Contains(got, "response.completed") {
			t.Fatal(got)
		}
	}
	p.counts(t, 3, 3, 1)
	s.Wait()
	check(t, s.Drain(t.Context()))
	reasons := s.Load().Continuation.ReasonsTotal
	if reasons["cold"] != 2 || reasons["output_unproven"] != 1 || reasons["reasoning_changed"] != 1 || reasons["base_changed"] != 1 || reasons["invalid_json"] != 1 {
		t.Fatal(reasons)
	}
	if !strings.Contains(debug.String(), "reason=cold finish_reason=reasoning_changed") || !strings.Contains(debug.String(), "reason=base_changed") {
		t.Fatal(debug.String())
	}
	var paid, lost, miss, skipped int
	check(t, s.DB.QueryRow(`SELECT count(*),
 count(*) FILTER (WHERE dispatch='ws_full' AND bridge_reason='cold' AND bridge_finish_reason='reasoning_changed'),
 count(*) FILTER (WHERE dispatch='ws_full' AND bridge_reason='base_changed' AND bridge_finish_reason IS NULL),
 count(*) FILTER (WHERE dispatch='http_full' AND bridge_reason='invalid_json' AND bridge_finish_reason IS NULL)
 FROM request_logs l JOIN request_settlements s ON l.id=s.request_id
 WHERE l.outcome='succeeded' AND s.cost_amount='0.006'`).Scan(&paid, &lost, &miss, &skipped))
	if paid != 4 || lost != 1 || miss != 1 || skipped != 1 {
		t.Fatalf("paid=%d lost=%d miss=%d skipped=%d", paid, lost, miss, skipped)
	}
}

func TestContinuationDeltaRejectsConflictingParent(t *testing.T) {
	p := &continuationPeer{handle: func(turn int, frame []byte) []string {
		if turn == 1 {
			return toolEvents()
		}
		if !bytes.Contains(frame, []byte(`"previous_response_id":"R1"`)) {
			t.Errorf("expected delta: %s", frame)
		}
		return textEvents("R2", `"other"`, "stale")
	}}
	s, url := p.serve(t, "auto")
	continuationPOST(t, url, nativeTurn(firstQuestion), 200)
	body, _ := continuationPOST(t, url, nativeTurn(firstQuestion, functionCall, toolOutput), 502)
	p.counts(t, 1, 2, 0)
	s.Wait()
	stats := s.Load().Continuation
	if !strings.Contains(body, "invalid_upstream_websocket_message") || strings.Contains(body, "stale") || stats.Idle != 0 || stats.ReasonsTotal["response_conflict"] != 1 {
		t.Fatalf("conflicting parent: %s; stats=%+v", body, stats)
	}
}

func TestContinuationChatReplayFailureReason(t *testing.T) {
	withPhase := textEvents("R1", `null`, "oak")
	for i := range withPhase {
		withPhase[i] = strings.Replace(withPhase[i], `"role":"assistant"`, `"role":"assistant","phase":"final_answer"`, 1)
	}
	failedScript := strings.NewReplacer("proto@example.test", "relay@example.test", "return s.toUpperCase()", `throw Error("failed")`).Replace(liveScript)
	for _, tc := range []struct {
		want, script string
		events       []string
	}{
		{"projection_unsupported", "", withPhase},
		{"not_replayable", failedScript, textEvents("R1", `null`, "oak")},
	} {
		t.Run(tc.want, func(t *testing.T) {
			p := &continuationPeer{handle: func(int, []byte) []string { return tc.events }}
			s, url := p.serve(t, "auto")
			publishChange(t, s, chatToResponses+tc.script)
			url = strings.TrimSuffix(url, "/responses") + "/chat/completions"
			body, _ := continuationPOST(t, url, `{"model":"client-model","stream":true,"messages":[`+firstQuestion+`]}`, 200)
			p.counts(t, 1, 1, 0)
			s.Wait()
			stats := s.Load().Continuation
			if !strings.Contains(body, "oak") || !strings.Contains(body, "[DONE]") || stats.Idle != 0 || stats.ReasonsTotal[tc.want] != 1 || stats.ReasonsTotal["output_unproven"] != 1 {
				t.Fatalf("chat: %s; stats=%+v", body, stats)
			}
		})
	}
}
