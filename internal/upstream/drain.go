package upstream

import "time"

const (
	RequestLimit = 30 * time.Minute
	DrainBytes   = 1 << 20
	DrainEvents  = 256
)

// Drain counts decoded protocol bytes and complete events after delivery stopped.
type Drain struct {
	Started       time.Time
	Duration      time.Duration
	Reason        string
	Bytes, Events int
}

func (d *Drain) Stop(f Facts, fallback string) {
	if d.Started.IsZero() {
		return
	}
	d.Duration = time.Since(d.Started)
	switch {
	case f.Malformed:
		d.Reason = "malformed"
	case f.Terminal != "":
		d.Reason = f.Terminal
	case f.UsageState == "final":
		d.Reason = "usage"
	case d.Events >= DrainEvents:
		d.Reason = "events"
	case d.Bytes >= DrainBytes:
		d.Reason = "bytes"
	default:
		d.Reason = fallback
	}
}
func (d Drain) Done(f Facts) bool {
	return f.Terminal != "" || f.Malformed || f.UsageState == "final" || d.Events >= DrainEvents || d.Bytes >= DrainBytes
}
