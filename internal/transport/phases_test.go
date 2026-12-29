package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"strings"
	"syscall"
	"testing"
	"time"
)

func uploadProgress(t *testing.T, o Options) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if n != 6 || err != nil {
			t.Errorf("upload: %d %v", n, err)
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	o.Head, o.UploadIdle = 100*time.Millisecond, 300*time.Millisecond
	tr := New(o)
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	reader, writer := io.Pipe()
	go func() {
		defer writer.Close()
		for range 6 {
			time.Sleep(80 * time.Millisecond)
			if _, err := writer.Write([]byte("x")); err != nil {
				return
			}
		}
	}()
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, reader)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal(resp.Status)
	}
}

func uploadStall(t *testing.T, o Options) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		<-release
	}))
	defer srv.Close()
	defer close(release)
	o.UploadIdle = 200 * time.Millisecond
	tr := New(o)
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, strings.NewReader(strings.Repeat("x", 16<<20)))
	_, err := tr.RoundTrip(req)
	if !errors.Is(err, ErrUploadTimeout) || Classify(err) != Uncertain || ctx.Err() != nil {
		t.Fatal(err, ctx.Err())
	}
}

func TestUploadAfterEarlyHints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	tr := New(Options{UploadIdle: 250 * time.Millisecond})
	defer tr.CloseIdleConnections()
	for _, tc := range []struct {
		name   string
		onHint func(*io.PipeWriter) error
		want   error
	}{
		{"read-failure", func(w *io.PipeWriter) error { return w.CloseWithError(syscall.EIO) }, syscall.EIO},
		{"stalled", func(*io.PipeWriter) error { return nil }, ErrUploadTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			reader, writer := io.Pipe()
			defer writer.Close()
			hint := make(chan struct{})
			ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{Got1xxResponse: func(_ int, _ textproto.MIMEHeader) error {
				close(hint)
				return tc.onHint(writer)
			}})
			req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, reader)
			_, err := tr.RoundTrip(req)
			awaitUpload(t, ctx, hint)
			if !errors.Is(err, tc.want) || errors.Is(err, ErrUpstreamResponse) || Classify(err) != Uncertain {
				t.Fatal(err)
			}
		})
	}
}

func TestHTTP2UploadIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan string, 1)
	stalledDone := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stall" {
			started <- r.RemoteAddr
			select {
			case <-ctx.Done():
			case <-r.Context().Done():
			}
			return
		}
		for range 12 {
			if _, err := io.CopyN(io.Discard, r.Body, 32<<10); err != nil {
				t.Error(err)
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
		w.Header().Set("Peer", r.RemoteAddr)
		w.(http.Flusher).Flush()
		select {
		case <-stalledDone:
		case <-ctx.Done():
			return
		}
		io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.Config.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 64 << 10, MaxReadFrameSize: 1 << 20}
	srv.StartTLS()
	defer srv.Close()
	tr := New(Options{UploadIdle: 250 * time.Millisecond, Head: time.Second})
	defer tr.CloseIdleConnections()
	tr.native.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	stalled := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/stall", strings.NewReader(strings.Repeat("x", 8<<20)))
		_, err := tr.RoundTrip(req)
		stalled <- err
		close(stalledDone)
	}()
	var peer string
	select {
	case peer = <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL, strings.NewReader(strings.Repeat("y", 12*32<<10)))
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := <-stalled; !errors.Is(err, ErrUploadTimeout) || Classify(err) != Uncertain {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "ok" || resp.ProtoMajor != 2 || resp.Header.Get("Peer") != peer {
		t.Fatal(resp.Proto, resp.Header, string(data), err)
	}
	if _, leased := tr.PoolStats(); leased != 0 {
		t.Fatal(leased)
	}
}

func TestHTTP2HeaderWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		select {
		case <-ctx.Done():
		case <-r.Context().Done():
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := New(Options{UploadIdle: 100 * time.Millisecond, Head: 250 * time.Millisecond})
	defer tr.CloseIdleConnections()
	tr.native.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	_, err := tr.RoundTrip(req)
	if !errors.Is(err, ErrHeaderTimeout) || !errors.Is(err, ErrUpstreamResponse) || Classify(err) != Uncertain {
		t.Fatal(err)
	}
}
