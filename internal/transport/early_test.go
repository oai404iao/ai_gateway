package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type pausedUpload struct {
	prefix                  *strings.Reader
	reading, resume, closed chan struct{}
	err                     error
	closing                 func()
}

const uploadPrefix = 32 << 10

func newPausedUpload(err error) *pausedUpload {
	return &pausedUpload{
		prefix: strings.NewReader(strings.Repeat("x", uploadPrefix)), err: err,
		reading: make(chan struct{}), resume: make(chan struct{}), closed: make(chan struct{}),
	}
}

func awaitUpload(t *testing.T, ctx context.Context, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Error("upload synchronization failed", ctx.Err())
	}
}

func (b *pausedUpload) Read(p []byte) (int, error) {
	if b.prefix.Len() > 0 {
		return b.prefix.Read(p)
	}
	close(b.reading)
	<-b.resume
	return 0, b.err
}

func (b *pausedUpload) Close() error {
	if b.closing != nil {
		b.closing()
	}
	close(b.closed)
	return nil
}

func TestHTTP2EarlyClose(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	upload := newPausedUpload(os.ErrClosed)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.CopyN(io.Discard, r.Body, uploadPrefix); err != nil {
			t.Error(err)
			return
		}
		select {
		case <-upload.reading:
		case <-ctx.Done():
			return
		}
		w.WriteHeader(413)
		io.WriteString(w, strings.Repeat("y", 256<<10))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := New(Options{})
	defer tr.CloseIdleConnections()
	tr.native.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	tr.testBeforeResponse = func() { awaitUpload(t, ctx, upload.closed) }
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, upload)
	req.ContentLength = 5 << 20
	resp, err := tr.RoundTrip(req)
	close(upload.resume)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ProtoMajor != 2 || resp.StatusCode != 413 {
		t.Fatal(resp.Proto, resp.Status)
	}
	if _, err := io.CopyN(io.Discard, resp.Body, 64<<10); err != nil {
		t.Fatal(err)
	}
	if _, leased := tr.PoolStats(); leased != 1 {
		t.Fatal("premature lease release", leased)
	}
	if err := resp.Body.Close(); err != nil || ctx.Err() != nil {
		t.Fatal("response close blocked", err, ctx.Err())
	}
	if _, leased := tr.PoolStats(); leased != 0 {
		t.Fatal("leaked lease", leased)
	}
}

func TestResponseDuringUploadClose(t *testing.T) {
	t.Parallel()
	earlyResponse(t, Options{}, true)
}

func TestHTTP2EarlyResponseDisconnect(t *testing.T) {
	t.Parallel()
	for _, status := range []int{200, 413} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			upload := newPausedUpload(syscall.EIO)
			var calls atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if _, err := io.CopyN(io.Discard, r.Body, uploadPrefix); err != nil {
					t.Error(err)
					return
				}
				awaitUpload(t, ctx, upload.reading)
				w.Header().Set("Content-Length", "262144")
				w.WriteHeader(status)
				io.WriteString(w, "start")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-ctx.Done():
				}
			}))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			defer srv.Close()
			tr := New(Options{Head: 100 * time.Millisecond})
			defer tr.CloseIdleConnections()
			tr.native.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			waiting := make(chan struct{})
			tr.testUploadWait = func() { close(waiting) }
			trace := &httptrace.ClientTrace{GotFirstResponseByte: func() {
				close(upload.resume)
				awaitUpload(t, ctx, waiting)
			}}
			req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "POST", srv.URL, upload)
			req.ContentLength = 5 << 20
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 5)
			if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "start" || resp.ProtoMajor != 2 || resp.StatusCode != status {
				t.Fatal(resp.Proto, resp.Status, string(buf), err)
			}
			srv.CloseClientConnections()
			_, err = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			awaitUpload(t, ctx, upload.closed)
			_, leased := tr.PoolStats()
			if ctx.Err() != nil || err == nil || errors.Is(err, syscall.EIO) || Classify(err) != Responded || calls.Load() != 1 || leased != 0 {
				t.Fatal("peer disconnect", err, ctx.Err(), calls.Load(), leased)
			}
		})
	}
}

func earlyResponse(t *testing.T, o Options, duringClose bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	upload := newPausedUpload(syscall.EIO)
	response := strings.Repeat("rejected", 32<<10)
	sendBody := make(chan struct{})
	tr := New(o)
	defer tr.CloseIdleConnections()
	sendHead := upload.reading
	tr.testBeforeResponse = func() {
		close(upload.resume)
		awaitUpload(t, ctx, upload.closed)
	}
	if duringClose {
		// HTTP/1 closes the failed source before WroteRequest reports the error.
		close(upload.resume)
		sendHead = make(chan struct{})
		headers := make(chan struct{})
		upload.closing = func() {
			close(sendHead)
			awaitUpload(t, ctx, headers)
		}
		tr.testBeforeResponse = func() { close(headers) }
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if _, err := io.CopyN(io.Discard, r.Body, uploadPrefix); err != nil {
			t.Error(err)
			return
		}
		awaitUpload(t, ctx, sendHead)
		w.Header().Set("Connection", "close")
		w.WriteHeader(413)
		w.(http.Flusher).Flush()
		select {
		case <-sendBody:
			io.WriteString(w, response)
		case <-ctx.Done():
		}
	}))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, upload)
	req.ContentLength = 5 << 20
	resp, err := tr.RoundTrip(req)
	close(sendBody)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 413 || string(data) != response || calls.Load() != 1 {
		t.Fatal(resp.Status, len(data), err, calls.Load())
	}
	awaitUpload(t, ctx, upload.closed)
}
