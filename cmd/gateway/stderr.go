package main

import (
	"bytes"
	"log/slog"
	"os"
	"sync"
	"time"
)

// A full pipe must not pin shutdown or the database lock. Only one write can
// outlive its caller; discard further output until the sink makes progress.
type commandStderr struct {
	mu      sync.Mutex
	pending <-chan struct{}
}

func (w *commandStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending != nil {
		select {
		case <-w.pending:
			w.pending = nil
		default:
			return 0, os.ErrDeadlineExceeded
		}
	}
	done := make(chan struct{})
	var n int
	var err error
	go func(data []byte) {
		n, err = os.Stderr.Write(data)
		close(done)
	}(bytes.Clone(p))
	select {
	case <-done:
		return n, err
	case <-time.After(10 * time.Millisecond):
		w.pending = done
		return 0, os.ErrDeadlineExceeded
	}
}

var stderr commandStderr

func logger(level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(&stderr, &slog.HandlerOptions{Level: level}))
}
