package codex

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

func preparedEdit(t *testing.T, ctx context.Context, base string) (*http.Request, func() body.SpoolStats) {
	t.Helper()
	dir := t.TempDir()
	var spool body.Spool
	wire := imageField("model", "m") + imageField("prompt", "p") + imageFile + strings.Repeat("A", 512<<10) + "\r\n" + imageEnd
	r := httptest.NewRequest("POST", "/", strings.NewReader(wire))
	r.Header.Set("Content-Type", imageContentType)
	m, err := spool.Edit(r, dir, 0, 1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	src, typ, err := m.OpenForChannel("m", false)
	if err != nil {
		t.Fatal(err)
	}
	file, n, err := imageEdit(ctx, typ, src, m.NewOutput)
	if err != nil {
		t.Fatal(err)
	}
	stats := func() body.SpoolStats { return spool.Stats(dir) }
	if v := stats(); v.Active != 2 || v.Bytes != int64(len(wire))+n || v.Written != uint64(v.Bytes) {
		t.Fatal(v)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base, file)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = n
	return req, stats
}

func uploadOptions() transport.Options {
	if socket := os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET"); socket != "" {
		return transport.Options{Kind: transport.Rust, Socket: socket}
	}
	return transport.Options{Kind: transport.Go}
}

type deferredClose struct {
	io.ReadCloser
	close func() error
}

func (c deferredClose) Close() error { return c.close() }

type interruptedUpload struct {
	io.ReadCloser
	remaining    int
	fail, failed chan struct{}
}

func (u *interruptedUpload) Read(p []byte) (int, error) {
	if u.remaining == 0 {
		<-u.fail
		close(u.failed)
		return 0, errors.Join(body.ErrStorage, syscall.EIO)
	}
	n, err := u.ReadCloser.Read(p[:min(len(p), u.remaining)])
	u.remaining -= n
	return n, err
}

func TestImageUploadReadFailure(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"partial", "response"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			const prefix = 32 << 10
			reject := strings.Repeat("rejected", 32<<10)
			fail, failed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(fail) })
			defer context.AfterFunc(ctx, release)()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.CopyN(io.Discard, r.Body, prefix); err != nil {
					t.Error(err)
					return
				}
				if name == "partial" {
					release()
					io.Copy(io.Discard, r.Body)
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Connection", "close")
				w.WriteHeader(413)
				w.(http.Flusher).Flush()
				select {
				case <-failed:
				case <-ctx.Done():
					return
				}
				io.WriteString(w, reject)
			}))
			defer srv.Close()
			tr := transport.New(uploadOptions())
			defer tr.CloseIdleConnections()
			req, stats := preparedEdit(t, ctx, srv.URL)
			src := req.Body
			closed := make(chan struct{})
			tracked := deferredClose{src, sync.OnceValue(func() error { defer close(closed); return src.Close() })}
			req.Body = &interruptedUpload{tracked, prefix, fail, failed}
			resp, err := tr.RoundTrip(req)
			release()
			if name == "response" {
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != 413 || string(data) != reject {
					t.Fatal(resp.StatusCode, len(data), err)
				}
			}
			if name == "partial" && (!errors.Is(err, body.ErrStorage) || !errors.Is(err, syscall.EIO) || errors.Is(err, transport.ErrUpstreamResponse) || transport.Classify(err) != transport.Uncertain) {
				t.Fatal(err)
			}
			select {
			case <-closed:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if v := stats(); v.Active != 0 || v.Bytes != 0 {
				t.Fatal(v)
			}
		})
	}
}

func TestImageLateUploadClose(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.WriteHeader(413)
		w.(http.Flusher).Flush()
	}))
	defer srv.Close()
	tr := transport.New(uploadOptions())
	defer tr.CloseIdleConnections()
	req, stats := preparedEdit(t, ctx, srv.URL)
	src := req.Body
	resume, closed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	req.Body = deferredClose{src, sync.OnceValue(func() error {
		select {
		case <-ctx.Done():
		case <-resume:
		}
		defer close(closed)
		return src.Close()
	})}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	v := stats()
	release()
	resp.Body.Close()
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	after := stats()
	t.Logf("transport=%s response=%d before Close=%+v after=%+v", uploadOptions().Kind, resp.StatusCode, v, after)
	if resp.StatusCode != 413 || v.Active != 1 || v.Bytes != req.ContentLength || after.Active != 0 || after.Bytes != 0 {
		t.Fatal("wrong upload lifetime")
	}
}

func TestImageUploadNotSent(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected dispatch") }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		options transport.Options
		want    error
	}{
		{"expired", transport.WithSendExpiry(t.Context(), time.Unix(1, 0)), uploadOptions(), transport.ErrExpired},
		{"cancelled", ctx, uploadOptions(), context.Canceled},
		{"missing socket", t.Context(), transport.Options{Kind: transport.Rust, Socket: t.TempDir() + "/missing"}, os.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := transport.New(tc.options)
			defer tr.CloseIdleConnections()
			req, stats := preparedEdit(t, t.Context(), srv.URL)
			_, err := tr.RoundTrip(req.WithContext(tc.ctx))
			if !errors.Is(err, tc.want) || transport.Classify(err) != transport.NotSent {
				t.Fatal(err)
			}
			if v := stats(); v.Active != 0 || v.Bytes != 0 || v.Failures != 0 {
				t.Fatal(v)
			}
		})
	}
}

func TestImageUploadInterrupted(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"cancel", "upstream disconnect"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.CopyN(io.Discard, r.Body, 1); err != nil {
					t.Error(err)
					return
				}
				if reason == "cancel" {
					cancel()
				}
				panic(http.ErrAbortHandler)
			}))
			defer srv.Close()
			tr := transport.New(uploadOptions())
			defer tr.CloseIdleConnections()
			req, stats := preparedEdit(t, ctx, srv.URL)
			src := req.Body
			closed := make(chan struct{})
			req.Body = deferredClose{src, sync.OnceValue(func() error { defer close(closed); return src.Close() })}
			_, err := tr.RoundTrip(req)
			if err == nil || transport.Classify(err) != transport.Uncertain {
				t.Fatal(err)
			}
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Fatal("upload not closed")
			}
			if v := stats(); v.Active != 0 || v.Bytes != 0 || v.Failures != 0 {
				t.Fatal(v)
			}
		})
	}
}
