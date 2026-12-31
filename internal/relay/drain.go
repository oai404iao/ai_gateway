package relay

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/upstream"
)

// Arm the absolute deadline even while the handler is blocked in its first decoder read.
func (s *Service) drainClock(ctx, client context.Context, cancel context.CancelFunc, q *attempt) (func() time.Time, func()) {
	armed := false
	start := sync.OnceValue(func() time.Time {
		if s.shutdown.Err() != nil {
			return time.Time{}
		}
		now := time.Now()
		timer := time.AfterFunc(s.CancelDrainTimeout, cancel)
		context.AfterFunc(ctx, func() { timer.Stop() })
		s.countDrain()
		armed = true
		return now
	})
	stop := context.AfterFunc(client, func() { start() })
	return start, func() {
		if !stop() {
			start() // Join the cancellation callback before checking armed.
		}
		// A terminal event can win the race with cancellation. Only a drain
		// entered by the handler will be retired by finish.
		if armed && q.phase != draining {
			s.leaveDrain("")
		}
	}
}

func (s *Service) drainSSE(ctx context.Context, q *attempt, start time.Time, idle *time.Timer, obs upstream.Observation, source io.Reader, buf []byte, n int, err error) {
	d := &q.drain
	if start.IsZero() || d.Done(q.facts) {
		return
	}
	q.phase = draining
	q.capture = nil
	d.Started = start
	defer s.stopDrain(ctx, q)
	initial := q.facts.Events
	for ctx.Err() == nil && time.Since(start) < s.CancelDrainTimeout {
		if n > 0 {
			idle.Reset(q.candidate.Idle)
		}
		for pending := buf[:n]; len(pending) > 0; {
			size := obs.PushEvent(pending)
			if size == 0 {
				return
			}
			d.Bytes += size
			q.facts = obs.Snapshot()
			q.timing.Observe(q.facts)
			d.Events = q.facts.Events - initial
			if d.Done(q.facts) || ctx.Err() != nil || time.Since(start) >= s.CancelDrainTimeout {
				return
			}
			pending = pending[size:]
		}
		if err != nil {
			if err == io.EOF {
				q.facts = obs.Finish()
				q.timing.Observe(q.facts)
			}
			return
		}
		n, err = source.Read(buf[:min(len(buf), upstream.DrainBytes-d.Bytes)])
	}
}

func (s *Service) stopDrain(ctx context.Context, q *attempt) {
	reason := "upstream_closed"
	switch {
	case s.shutdown.Err() != nil:
		reason = "shutdown"
	case ctx.Err() == context.DeadlineExceeded:
		reason = "request_deadline"
	case time.Since(q.drain.Started) >= s.CancelDrainTimeout:
		reason = "timeout"
	case ctx.Err() != nil:
		reason = "idle"
	}
	q.drain.Stop(q.facts, reason)
}

func (s *Service) enterDrain(q *attempt) {
	q.phase = draining
	q.capture = nil
	s.countDrain()
}

func (s *Service) countDrain() {
	s.drainMu.Lock()
	s.draining++
	s.drainMu.Unlock()
}

func (s *Service) leaveDrain(reason string) {
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
	s.draining--
	if reason == "" {
		return
	}
	if s.drainStops == nil {
		s.drainStops = make(map[string]uint64)
	}
	s.drainStops[reason]++
}
