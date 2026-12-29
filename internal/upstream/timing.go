package upstream

import "time"

// Timing follows a single exchange, including events observed after delivery stops.
type Timing struct {
	Dispatched, FirstByte, FirstEvent, FirstOutput, Terminal time.Time
	FirstWrite, DeliveryEnd                                  time.Time
}

func (t *Timing) Observe(f Facts) {
	if f.ProtocolEvent && t.FirstEvent.IsZero() {
		t.FirstEvent = time.Now()
	}
	if f.Output && t.FirstOutput.IsZero() {
		t.FirstOutput = time.Now()
	}
	if f.Terminal != "" && t.Terminal.IsZero() {
		t.Terminal = time.Now()
	}
}
