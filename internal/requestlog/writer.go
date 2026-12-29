package requestlog

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oai404iao/ai_gateway/internal/ledger"
)

const Capacity = 256

type Stats struct {
	Depth                      int
	Written, Dropped, Failures uint64
}
type Writer struct {
	db                         *sql.DB
	sqlite                     bool
	pipeline                   *ledger.Pipeline
	queue                      chan LogEntry
	mu                         sync.Mutex
	idle                       chan struct{}
	stop                       context.CancelFunc
	closed                     bool
	written, dropped, failures atomic.Uint64
	nextReport                 time.Time
	consecutive                int
}

func New(db *sql.DB, sqlite bool, p *ledger.Pipeline) *Writer {
	return &Writer{db: db, sqlite: sqlite, pipeline: p, queue: make(chan LogEntry, Capacity)}
}

func (w *Writer) Stats() Stats {
	return Stats{len(w.queue), w.written.Load(), w.dropped.Load(), w.failures.Load()}
}

func (w *Writer) TryEnqueue(entry LogEntry) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		w.dropped.Add(1)
		return false
	}
	select {
	case w.queue <- entry:
		if w.idle == nil {
			w.idle = make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			w.stop = cancel
			go w.run(ctx)
		}
		return true
	default:
		w.dropped.Add(1)
		return false
	}
}

func (w *Writer) run(lifetime context.Context) {
	for {
		w.mu.Lock()
		if len(w.queue) == 0 {
			w.stop()
			close(w.idle)
			w.idle = nil
			w.mu.Unlock()
			return
		}
		entry := <-w.queue
		w.mu.Unlock()
		if w.consecutive >= 3 {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-lifetime.Done():
			}
		}
		ctx, cancel := context.WithTimeout(lifetime, 500*time.Millisecond)
		err := entry.write(ctx, w.db, w.sqlite, w.pipeline.DatabaseID())
		cancel()
		if err == nil {
			w.written.Add(1)
			w.consecutive = 0
			continue
		}
		if lifetime.Err() != nil {
			w.dropped.Add(1)
			continue
		}
		w.failures.Add(1)
		w.consecutive++
		if time.Now().After(w.nextReport) {
			slog.Warn("request_log_write_failed", "id", entry.args[0])
			w.nextReport = time.Now().Add(10 * time.Second)
		}
	}
}

func (w *Writer) Shutdown(ctx context.Context) {
	w.mu.Lock()
	w.closed = true
	for len(w.queue) > 0 {
		<-w.queue
		w.dropped.Add(1)
	}
	if w.stop != nil {
		w.stop()
	}
	w.mu.Unlock()
	w.Drain(ctx)
}

func (w *Writer) Drain(ctx context.Context) {
	w.mu.Lock()
	idle := w.idle
	w.mu.Unlock()
	if idle == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	select {
	case <-idle:
	case <-ctx.Done():
	}
}
