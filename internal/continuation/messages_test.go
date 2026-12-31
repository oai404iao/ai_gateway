package continuation

import (
	"strings"
	"testing"
)

func TestMessagesToolDelivery(t *testing.T) {
	const delivered = `{"type":"message_start","message":{"type":"message","id":"R","role":"assistant","content":[]}}
{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c","name":"f","input":{}}}
{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}
{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"1}"}}
{"type":"content_block_stop","index":0}
{"type":"message_delta","delta":{"stop_reason":"tool_use"}}
{"type":"message_stop"}`
	record := func(events string) *Recorder {
		r := NewRecorder(request(t, Messages, user), "", false)
		for _, e := range []string{created("R"), done(0, compact), completed("R", compact)} {
			check(t, r.Raw([]byte(e)), Reason(""))
		}
		for e := range strings.SplitSeq(events, "\n") {
			r.Delivered([]byte(e))
		}
		return r
	}
	success(t, record(delivered), "R")
	failed(t, record(strings.Replace(delivered, `"c"`, `"other"`, 1)), "delivery_changed")
	failed(t, record(strings.Replace(delivered, `"1}"`, `"2}"`, 1)), "delivery_changed")
	failed(t, record(strings.Replace(delivered, `"index":0`, `"index":1`, 1)), "delivery_changed")
	failed(t, record(strings.TrimSuffix(delivered, "\n"+`{"type":"message_stop"}`)), "delivery_changed")
}
