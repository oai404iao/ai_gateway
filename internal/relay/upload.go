package relay

import (
	"io"
	"net/http"
	"sync"
	"time"
)

type uploadBody struct {
	io.ReadCloser
	header http.Header
}

func (b *uploadBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.header.Del("Connection")
		b.header = nil
	}
	return n, err
}

func guardUploads(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.ProtoMajor != 1 || r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		// Until wire EOF, prevent net/http from draining before the first write.
		body := &uploadBody{r.Body, w.Header()}
		body.header.Set("Connection", "close")
		r.Body = body
		defer func() {
			// After the handler returns net/http can still drain in Body.Close.
			if body.header != nil {
				_ = http.NewResponseController(w).SetReadDeadline(time.Now())
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// All stream writes (including flush and cleanup) share the shutdown fence.
type deadlineWriter struct {
	http.ResponseWriter
	mu                     sync.Mutex
	stopped, uploadStopped bool
}

func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *deadlineWriter) SetWriteDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return http.ErrServerClosed
	}
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(d)
}

func (w *deadlineWriter) readDeadline(d time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.stopped && !w.uploadStopped && http.NewResponseController(w.ResponseWriter).SetReadDeadline(d) == nil
}

func (w *deadlineWriter) stopUpload() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.uploadStopped = true
	_ = http.NewResponseController(w.ResponseWriter).SetReadDeadline(time.Now())
}

func (w *deadlineWriter) interrupt() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetReadDeadline(time.Now())
	_ = rc.SetWriteDeadline(time.Now())
}

type wireUpload struct {
	io.ReadCloser
	writer           *deadlineWriter
	hard             time.Time
	idle             time.Duration
	started, expired bool
	deadline         time.Time
	readErr          error
}

func (b *wireUpload) renew() {
	d := time.Now().Add(b.idle)
	if b.hard.Before(d) {
		d = b.hard
	}
	if b.writer.readDeadline(d) {
		b.deadline = d
	}
}

func (b *wireUpload) Read(p []byte) (int, error) {
	if !b.started {
		b.renew()
		b.started = true
	}
	n, err := b.ReadCloser.Read(p)
	switch {
	case err == io.EOF:
		b.writer.readDeadline(time.Time{})
	case err != nil:
		b.readErr = err
		b.expired = !b.deadline.IsZero() && !time.Now().Before(b.deadline)
	case n > 0:
		b.renew()
	}
	return n, err
}
