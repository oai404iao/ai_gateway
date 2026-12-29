package upstream_test

import (
	"testing"

	"github.com/oai404iao/ai_gateway/internal/provider/codex"
)

func TestNamedCodexEvents(t *testing.T) {
	o := codex.Provider{}.Observer("responses", true)
	o.Push([]byte(`event: error
data: {"type":"error","error":{"code":"notice"}}

event: response.cancelled
data: {"type":"response.cancelled"}

data: {"type":"response.output_text.delta","delta":"x","usage":{"input_tokens":3,"output_tokens":1}}

`))
	if f := o.Snapshot(); f.Terminal != "" || f.UsageState != "partial" || f.Usage.OutputTokens != 1 {
		t.Fatalf("delta: %+v", f)
	}
	o.Push([]byte(`event: response.incomplete
data: {"type":"response.incomplete","response":{"id":"r","incomplete_details":{"reason":"interrupted"},"usage":{"input_tokens":3,"output_tokens":2}}}

`))
	if f := o.Finish(); f.Terminal != "completed" || f.UsageState != "final" || f.Usage.OutputTokens != 2 {
		t.Fatalf("interruption: %+v", f)
	}
}
