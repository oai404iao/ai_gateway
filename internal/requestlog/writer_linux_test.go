package requestlog

import (
	"testing"

	"github.com/oai404iao/ai_gateway/internal/ledger"
)

func TestFullQueueDropsNewest(t *testing.T) {
	w := New(nil, true, nil)
	w.idle = make(chan struct{})
	e := ledger.Event{ID: "first", TTFTMS: new(2), AllowExtraCredits: new(true)}
	entry := NewEntry(e, Client{})
	for _, v := range entry.args {
		switch v.(type) {
		case nil, int, string, int64, bool:
		default:
			t.Fatalf("retained non-scalar %T", v)
		}
	}
	for range Capacity {
		if !w.TryEnqueue(entry) {
			t.Fatal("premature drop")
		}
	}
	if w.TryEnqueue(NewEntry(ledger.Event{ID: "extra"}, Client{})) || w.Stats() != (Stats{Depth: 256, Dropped: 1}) {
		t.Fatal(w.Stats())
	}
	for range Capacity {
		if (<-w.queue).args[0] != "first" {
			t.Fatal("evicted earlier record")
		}
	}
}
