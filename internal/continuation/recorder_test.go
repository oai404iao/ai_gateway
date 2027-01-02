package continuation

import (
	"fmt"
	"strings"
	"testing"
)

const (
	msg     = `{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}`
	compact = `{"type":"function_call","call_id":"c","name":"f","arguments":"{\"x\":1}"}`
)

func created(id string) string { return `{"type":"response.created","response":{"id":"` + id + `"}}` }

func done(index int, item string) string {
	return fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, index, item)
}

func completed(id string, items ...string) string {
	return `{"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":[` + strings.Join(items, ",") + `]}}`
}

func feed(t *testing.T, r *Recorder, events ...string) {
	t.Helper()
	for _, event := range events {
		check(t, r.Raw([]byte(event)), Reason(""))
		r.Delivered([]byte(event))
	}
}

func success(t *testing.T, r *Recorder, id string) Proof {
	t.Helper()
	p, got, why := r.Finish(true)
	check(t, why, Reason(""))
	check(t, got, id)
	return p
}

func TestThreeTurns(t *testing.T) {
	// Pi 1.12.0 processResponsesStream → convertResponsesMessages.
	const user = `{"role":"user","content":[{"type":"input_text","text":"hi"}]}`
	const call = `{"type":"function_call","id":"fc_1","call_id":"c","status":"completed","name":"f","arguments":"{ \"x\": 1 }"}`
	const compact = `{"type":"function_call","id":"fc_1","call_id":"c","name":"f","status":"completed","arguments":"{\"x\":1}"}`
	a := request(t, Pi, user)
	first := NewRecorder(a, "", false)
	feed(t, first, created("R1"), done(0, call), completed("R1", call))
	p := success(t, first, "R1")
	b := request(t, Pi, user, compact, result)
	check(t, Compare(b, []Proof{p}), Decision{Index: 0, From: 2, Kind: "pi_replay"})
	check(t, string(b.Suffix(2)), `[`+result+`]`)
	check(t, Compare(b, []Proof{p, p}).Reason, Reason("ambiguous"))
	second := NewRecorder(b, "R1", false)
	feed(t, second, created("R2"), done(0, msg), strings.Replace(completed("R2", msg), `"status"`, `"previous_response_id":"R1","status"`, 1))
	p2 := success(t, second, "R2")
	c := request(t, Pi, user, compact, result, msg, user)
	check(t, Compare(c, []Proof{p2}), Decision{Index: 0, From: 4, Kind: "exact"})
	check(t, string(c.Suffix(4)), `[`+user+`]`)
	check(t, Compare(request(t, Pi, user, call, result, msg, user), []Proof{p2}).Reason, Reason("base_changed"))
	check(t, Compare(request(t, Pi, user, compact, result, user), []Proof{p2}).Reason, Reason("echo_changed"))
	check(t, Compare(request(t, Pi, user, compact, result, msg), []Proof{p2}).Reason, Reason("empty_suffix"))
	third := NewRecorder(c, "R2", true)
	feed(t, third, created("R3"), done(0, msg), completed("R3", msg))
	check(t, success(t, third, "R3").Inputs, 5)
}

func TestParallelCalls(t *testing.T) {
	call2 := strings.Replace(call, `"c"`, `"b"`, 1)
	result2 := strings.Replace(result, `"c"`, `"b"`, 1)
	r := NewRecorder(request(t, Strict, user), "", false)
	feed(t, r, created("R"), done(1, call2), done(0, call), completed("R", call, call2))
	p := success(t, r, "R")
	match := func(items ...string) Decision { return Compare(request(t, Strict, items...), []Proof{p}) }
	check(t, match(user, call, call2, result2, result).From, 3)
	check(t, match(user, call2, call, result2, result).Index, -1)
	check(t, match(user, compact, call2, result2, result).Index, -1)
	check(t, match(user, call, call2, result).Index, -1)
	check(t, match(user, call, call2, result, result).Index, -1)
	check(t, match(user, call, call2, result, result2, msg).Index, -1)
}

func TestChatDelivery(t *testing.T) {
	const text = `{"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}`
	const tool = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function","id":"c","function":{"name":"f","arguments":"{\"x\":"}}]}}]}`
	const args = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`
	const end = `{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
	const projected = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`
	record := func(message, content, arguments string) *Recorder {
		r := NewRecorder(request(t, Chat, user), "", false)
		for _, event := range []string{created("R"), done(0, message), done(1, compact), completed("R", message, compact)} {
			check(t, r.Raw([]byte(event)), Reason(""))
		}
		for _, event := range []string{content, tool, arguments, end, "[DONE]"} {
			r.Delivered([]byte(event))
		}
		return r
	}
	p := success(t, record(msg, text, args), "R")
	check(t, Compare(request(t, Chat, user, projected, compact, result), []Proof{p}), Decision{Index: 0, From: 3, Kind: "chat"})
	check(t, Compare(request(t, Chat, user, projected, call, result), []Proof{p}).Index, -1)
	failed(t, record(msg, strings.Replace(text, "ok", "no", 1), args), "delivery_changed")
	failed(t, record(msg, text, strings.Replace(args, "1}", "2}", 1)), "delivery_changed")
	failed(t, record(strings.Replace(msg, `"id"`, `"phase":"commentary","id"`, 1), text, args), "projection_unsupported")
	failed(t, record(`{"type":"reasoning","encrypted_content":"x"}`, text, args), "projection_unsupported")
}

func failed(t *testing.T, r *Recorder, want Reason) {
	t.Helper()
	p, id, reason := r.Finish(true)
	check(t, reason, want)
	check(t, id, "")
	check(t, p, Proof{})
}

func TestProofNeedsCompletionAndDelivery(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","output_index":0,"item_id":"m1","content_index":0,"delta":"ok"}`
	full := request(t, Strict, user)
	complete := completed("R", msg)
	for _, tc := range []struct {
		reason Reason
		events []string
	}{
		{"output_missing", []string{created("R"), complete}},
		{"output_missing", []string{created("R"), done(1, msg), complete}},
		{"output_changed", []string{created("R"), done(0, msg), strings.Replace(complete, "ok", "no", 1)}},
		{"output_invalid", []string{created("R"), strings.Replace(delta, "ok", "no", 1), done(0, msg), complete}},
		{"output_invalid", []string{created("R"), strings.Replace(delta, "m1", "m2", 1), done(0, msg), complete}},
		{"sequence_invalid", []string{numbered(0, created("R")), numbered(2, done(0, msg)), complete}},
	} {
		r := NewRecorder(full, "", false)
		feed(t, r, tc.events...)
		failed(t, r, tc.reason)
	}
	r := NewRecorder(full, "", false)
	feed(t, r, created("R"), delta, done(0, msg), complete)
	_, _, why := r.Finish(false)
	check(t, why, Reason("delivery_incomplete"))
	success(t, r, "R")
	rewritten := NewRecorder(full, "", false)
	for _, event := range []string{created("R"), delta, done(0, msg), complete} {
		check(t, rewritten.Raw([]byte(event)), Reason(""))
		rewritten.Delivered([]byte(strings.Replace(event, "ok", "no", 1)))
	}
	failed(t, rewritten, "delivery_changed")
	noEcho := NewRecorder(full, "parent", false)
	feed(t, noEcho, created("R"), done(0, msg), complete)
	failed(t, noEcho, "parent_not_echoed")
	wrong := NewRecorder(full, "parent", true)
	check(t, wrong.Raw([]byte(`{"type":"response.created","response":{"id":"R","previous_response_id":"other"}}`)), Reason("response_conflict"))
	failed(t, wrong, "response_conflict")
}

func TestCrossTurnConflictEvenAfterProofLoss(t *testing.T) {
	r := NewRecorder(request(t, Strict, user), "R0", true)
	check(t, r.Raw([]byte(`{"type":"response.created","response_id":"old","response":{"id":"R1"}}`)), Reason("response_conflict"))
	r = NewRecorder(request(t, Strict, user), "R0", true)
	check(t, r.Raw([]byte(created("R1"))), Reason(""))
	check(t, r.Raw([]byte(`{"type":"unrecognized"}`)), Reason(""))
	check(t, r.Raw([]byte(completed("old", msg))), Reason("response_conflict"))
}

func TestOwnershipOutsideProofBudget(t *testing.T) {
	ext := strings.Repeat("[", 130) + "0" + strings.Repeat("]", 130)
	full := request(t, Strict, user)
	for _, fields := range []string{
		`"response":{"id":"R1"}`,
		`"response_id":"R1"`,
		`"response":{"previous_response_id":"other"}`,
		`"previous_response_id":"other"`,
	} {
		r := NewRecorder(full, "R1", true)
		frame := `{"type":"response.completed","ext":` + ext + `,` + fields + `}`
		check(t, r.Raw([]byte(frame)), Reason("response_conflict"))
		failed(t, r, "response_conflict")
	}
	r := NewRecorder(full, "R1", true)
	feed(t, r, created("R2"), done(0, msg), `{"ext":`+ext+`,`+completed("R2", msg)[1:])
	failed(t, r, "invalid_event")
}

func TestControlOwnership(t *testing.T) {
	full := request(t, Strict, user)
	r := NewRecorder(full, "R1", true)
	check(t, r.Raw([]byte(`{"type":"response.metadata","response_id":"R2"}`)), Reason(""))
	feed(t, r, created("R2"), done(0, msg), completed("R2", msg))
	success(t, r, "R2")
	conflict := NewRecorder(full, "R1", true)
	check(t, conflict.Raw([]byte(`{"type":"response.metadata","response_id":"R1"}`)), Reason("response_conflict"))
	conflict = NewRecorder(full, "R1", true)
	check(t, conflict.Raw([]byte(`{"type":"response.metadata","response_id":"R2"}`)), Reason(""))
	check(t, conflict.Raw([]byte(created("R3"))), Reason("response_conflict"))
}

func TestIdentityRestoration(t *testing.T) {
	item := strings.Replace(msg, `"role"`, `"internal_chat_message_metadata_passthrough":{"turn_id":"mapped"},"role"`, 1)
	restore := func(data []byte) []byte { return []byte(strings.Replace(string(data), "mapped", "original", 1)) }
	r := NewRecorder(request(t, Strict, user), "", false)
	r.Restore(restore)
	for _, e := range []string{created("R"), done(0, item), completed("R", item)} {
		check(t, r.Raw([]byte(e)), Reason(""))
		r.Delivered(restore([]byte(e)))
	}
	p := success(t, r, "R")
	check(t, Compare(request(t, Strict, user, item, user), []Proof{p}).From, 2)
	check(t, Compare(request(t, Strict, user, string(restore([]byte(item))), user), []Proof{p}).Index, -1)
}
