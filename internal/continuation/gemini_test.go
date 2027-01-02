package continuation

import (
	"strings"
	"testing"
)

func TestGeminiCallDelivery(t *testing.T) {
	const raw = `{"type":"function_call","call_id":"c","name":"f","arguments":"{ \"x\": 9007199254740993, \"a\": [] }"}`
	const projected = `{"type":"function_call","call_id":"c","name":"f","arguments":"{\"a\":[],\"x\":9007199254740993}"}`
	const delivered = `{"responseId":"R","candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"c","name":"f","args":{"a":[],"x":9007199254740993}}}]}}]}`
	const stop = `{"responseId":"R","candidates":[{"index":0,"finishReason":"STOP"}]}`
	record := func(item, part, terminal string) *Recorder {
		r := NewRecorder(request(t, Gemini, user), "", false)
		for _, e := range []string{created("R"), done(0, item), completed("R", item)} {
			check(t, r.Raw([]byte(e)), Reason(""))
		}
		r.Delivered([]byte(part))
		r.Delivered([]byte(terminal))
		return r
	}
	p := success(t, record(raw, delivered, stop), "R")
	check(t, Compare(request(t, Gemini, user, projected, result), []Proof{p}), Decision{Index: 0, From: 2, Kind: "gemini"})
	changed := strings.Replace(projected, "9007199254740993", "9007199254740992", 1)
	check(t, Compare(request(t, Gemini, user, changed, result), []Proof{p}).Reason, Reason("echo_changed"))
	failed(t, record(raw, strings.Replace(delivered, "9007199254740993", "9007199254740992", 1), stop), "delivery_changed")
	failed(t, record(raw, strings.Replace(delivered, `"c"`, `"other"`, 1), stop), "delivery_changed")
	failed(t, record(raw, delivered, strings.Replace(stop, "STOP", "MAX_TOKENS", 1)), "delivery_changed")
	failed(t, record(strings.Replace(raw, `\"a\": []`, `\"x\":1,\"a\": []`, 1), delivered, stop), "projection_unsupported")
}
