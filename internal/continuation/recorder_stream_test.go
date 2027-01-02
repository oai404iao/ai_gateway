package continuation

import (
	"fmt"
	"strings"
	"testing"
)

func numbered(seq int, event string) string {
	return fmt.Sprintf(`{"sequence_number":%d,%s`, seq, event[1:])
}

func TestRecorderCodexTerminal(t *testing.T) {
	const reasoning = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"}`
	const metadata = `{"type":"response.metadata","response_id":"R","metadata":{"openai_verification_recommendation":[]}}`
	const answer = `{"type":"message","id":"m1","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"ok","annotations":[],"logprobs":[]}]}`
	const delta = `{"type":"response.output_text.delta","output_index":1,"item_id":"m1","content_index":0,"delta":"ok"}`
	for _, tc := range []struct {
		name, terminal string
		control        bool
	}{
		{"missing", ``, false},
		{"empty", `,"output":[]`, false},
		{"null", `,"output":null`, false},
		{"metadata", `,"output":[` + reasoning + `,` + answer + `]`, true},
		{"metadata_empty", `,"output":[]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRecorder(request(t, Strict, user), "", false)
			feed(t, r, numbered(0, created("R")))
			n := 1
			if tc.control {
				check(t, r.Raw([]byte(numbered(n, metadata))), Reason(""))
				n++
			}
			feed(t, r, numbered(n, done(0, reasoning)), numbered(n+1, delta), numbered(n+2, done(1, answer)),
				numbered(n+3, `{"type":"response.completed","response":{"id":"R","status":"completed","usage":{"output_tokens":7}`+tc.terminal+`}}`))
			p := success(t, r, "R")
			check(t, Compare(request(t, Strict, user, reasoning, answer, user), []Proof{p}).From, 3)
			wrong := strings.Replace(reasoning, "opaque", "changed", 1)
			check(t, Compare(request(t, Strict, user, wrong, answer, user), []Proof{p}).Index, -1)
		})
	}
}

func TestRecorderUnindexedDoneOnly(t *testing.T) {
	// codex-rs/core/tests/common/responses.rs: ev_assistant_message, ev_function_call, ev_completed.
	r := NewRecorder(request(t, Strict, user), "", false)
	feed(t, r, created("R"), `{"type":"response.output_item.done","item":`+msg+`}`,
		`{"type":"response.output_item.done","item":`+call+`}`, `{"type":"response.completed","response":{"id":"R","usage":{"output_tokens":2}}}`)
	p := success(t, r, "R")
	check(t, Compare(request(t, Strict, user, msg, call, result), []Proof{p}).From, 3)
}

func TestRecorderRecheckedSequenceGap(t *testing.T) {
	r := NewRecorder(request(t, Strict, user), "", false)
	feed(t, r, numbered(0, created("R")), numbered(2, done(0, msg)), numbered(3, completed("R", msg)))
	success(t, r, "R")
}

func TestRecorderPiReasoningBackfill(t *testing.T) {
	const noCipher = `{"type":"reasoning","id":"rs_1","summary":[]}`
	const cipher = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"}`
	r := NewRecorder(request(t, Pi, user), "", false)
	feed(t, r, created("R"), done(0, noCipher), completed("R", cipher))
	p := success(t, r, "R")
	check(t, Compare(request(t, Pi, user, cipher, user), []Proof{p}).From, 2)
	check(t, Compare(request(t, Pi, user, noCipher, user), []Proof{p}).Index, -1)
	for _, item := range []string{strings.Replace(cipher, "opaque", "changed", 1), noCipher, strings.Replace(cipher, "rs_1", "rs_2", 1)} {
		r := NewRecorder(request(t, Pi, user), "", false)
		feed(t, r, created("R"), done(0, cipher), completed("R", item))
		failed(t, r, "reasoning_changed")
	}
	added := `{"type":"response.output_item.added","output_index":0,"item":` + cipher + `}`
	r = NewRecorder(request(t, Pi, user), "", false)
	feed(t, r, created("R"), added, done(0, strings.Replace(cipher, "opaque", "changed", 1)), completed("R"))
	failed(t, r, "output_invalid")
}

func TestRecorderRejectsInsufficientEvidence(t *testing.T) {
	start, item, end := created("R"), done(0, msg), completed("R")
	const implicit = `{"type":"response.output_item.done","item":` + call + `}`
	const partial = `{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"m2","content":[]}}`
	const transformed = `{"type":"response.completed","response":{"id":"R","input_transformations":[{"type":"remove_reasoning"}]}}`
	for _, tc := range []struct {
		name   string
		reason Reason
		events []string
	}{
		{"no_created", "missing_created", []string{item, end}},
		{"no_created_id", "invalid_event", []string{`{"type":"response.created","response":{}}`, item, end}},
		{"no_terminal", "terminal_missing", []string{start, item}},
		{"no_terminal_id", "terminal_invalid", []string{start, item, `{"type":"response.completed","response":{}}`}},
		{"failed", "terminal_invalid", []string{start, item, strings.Replace(end, `"status":"completed"`, `"status":"failed"`, 1)}},
		{"root_error", "terminal_invalid", []string{start, item, `{"type":"response.completed","response":{"id":"R"},"error":{"message":"bad"}}`}},
		{"response_error", "terminal_invalid", []string{start, item, `{"type":"response.completed","response":{"id":"R","error":{"message":"bad"}}}`}},
		{"bad_output", "terminal_invalid", []string{start, item, strings.Replace(end, `[]`, `{}`, 1)}},
		{"missing_done", "output_missing", []string{start, item, partial, end}},
		{"no_done", "output_missing", []string{start, end}},
		{"partial_output", "output_missing", []string{start, item, done(1, call), completed("R", msg)}},
		{"mixed_indices", "output_invalid", []string{start, item, implicit, end}},
		{"missing_index", "output_missing", []string{start, done(1, msg), end}},
		{"duplicate_id", "output_invalid", []string{start, item, done(1, msg), end}},
		{"duplicate_call", "output_invalid", []string{start, done(0, call), done(1, call), end}},
		{"transformed", "input_transformed", []string{start, item, transformed}},
		{"unknown", "output_unsupported", []string{start, done(0, `{"type":"compaction"}`), end}},
		{"backwards", "sequence_invalid", []string{numbered(2, start), numbered(1, item), numbered(3, completed("R", msg))}},
		{"duplicate", "sequence_invalid", []string{numbered(0, start), numbered(0, item), numbered(1, completed("R", msg))}},
		{"gap", "sequence_gap", []string{numbered(0, start), numbered(2, item), numbered(3, end)}},
		{"gap_bad_output", "output_changed", []string{numbered(0, start), numbered(2, item), numbered(3, completed("R", call))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRecorder(request(t, Strict, user), "parent", true)
			feed(t, r, tc.events...)
			failed(t, r, tc.reason)
		})
	}
}

func TestRecorderChecksDeliveryWithoutRepeatedOutput(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","output_index":0,"item_id":"m1","content_index":0,"delta":"ok"}`
	start, item, end := created("R"), done(0, msg), completed("R")
	for name, events := range map[string][]string{
		"missing_delta":   {start, item, end},
		"changed_phase":   {start, delta, strings.Replace(item, `"id":"m1"`, `"phase":"commentary","id":"m1"`, 1), end},
		"response_parent": {start, delta, item, `{"type":"response.completed","response":{"id":"R","status":"completed","previous_response_id":"WRONG"}}`},
		"root_parent":     {start, delta, item, `{"type":"response.completed","response":{"id":"R"},"previous_response_id":"WRONG"}`},
		"root_error":      {start, delta, item, `{"type":"response.completed","response":{"id":"R"},"error":{"message":"bad"}}`},
		"response_error":  {start, delta, item, `{"type":"response.completed","response":{"id":"R","error":{"message":"bad"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := NewRecorder(request(t, Strict, user), "parent", true)
			for _, event := range []string{start, delta, item, end} {
				check(t, r.Raw([]byte(event)), Reason(""))
			}
			for _, event := range events {
				r.Delivered([]byte(event))
			}
			failed(t, r, "delivery_changed")
		})
	}
	r := NewRecorder(request(t, Strict, user), "parent", false)
	feed(t, r, start, delta, item)
	check(t, r.Raw([]byte(`{"type":"response.completed","response":{"id":"R","previous_response_id":"parent"}}`)), Reason(""))
	r.Delivered([]byte(`{"type":"response.completed","response":{"id":"R","previous_response_id":null,"error":null}}`))
	success(t, r, "R")
}

func TestRecorderCustomTool(t *testing.T) {
	const added = `{"type":"response.output_item.added","output_index":0,"item":{"type":"custom_tool_call","id":"ctc_1","call_id":"c","name":"patch","namespace":"tools","input":""}}`
	const delta = `{"type":"response.custom_tool_call_input.delta","output_index":0,"item_id":"ctc_1","delta":"abc"}`
	const final = `{"type":"response.custom_tool_call_input.done","output_index":0,"item_id":"ctc_1","input":"abc"}`
	const tool = `{"type":"custom_tool_call","id":"ctc_1","call_id":"c","name":"patch","namespace":"tools","input":"abc","status":"completed"}`
	record := func(item string) *Recorder {
		r := NewRecorder(request(t, Strict, user), "", false)
		feed(t, r, created("R"), added, delta, final, done(0, item), completed("R"))
		return r
	}
	success(t, record(tool), "R")
	for _, old := range []string{`"ctc_1"`, `"c"`, `"patch"`, `"tools"`, `"abc"`} {
		failed(t, record(strings.Replace(tool, old, `"other"`, 1)), "output_invalid")
	}
}

func TestRecorderProofBudget(t *testing.T) {
	r := NewRecorder(request(t, Strict, user), "", false)
	feed(t, r, created("R"))
	for i := range 300 {
		feed(t, r, done(i, strings.Replace(msg, "m1", fmt.Sprintf("m%d", i), 1)))
	}
	feed(t, r, completed("R"))
	failed(t, r, "proof_budget")
	check(t, r.Raw([]byte(created("other"))), Reason("response_conflict"))
}
