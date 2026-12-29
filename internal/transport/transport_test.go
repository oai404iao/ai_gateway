package transport

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/coder/websocket"
)

func TestNative(t *testing.T) { contract(t, Options{}) }
func TestRust(t *testing.T) {
	t.Parallel()
	bin := os.Getenv("GATEWAY_TRANSPORT_BIN")
	if bin == "" {
		t.Skip("set GATEWAY_TRANSPORT_BIN to run against the Rust executable")
	}
	socket := filepath.Join(t.TempDir(), "t.sock")
	cmd := exec.Command(bin, socket)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("socket unavailable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	contract(t, Options{Kind: Rust, Socket: socket})
}
func contract(t *testing.T, o Options) {
	tr := New(o)
	defer tr.CloseIdleConnections()
	t.Run("fresh", func(t *testing.T) { freshConnection(t, tr) })
	t.Run("pre-header", func(t *testing.T) { preHeader(t, tr) })
	t.Run("early-response", func(t *testing.T) { earlyResponse(t, o, false) })
	t.Run("upload-progress", func(t *testing.T) { uploadProgress(t, o) })
	t.Run("upload-stall", func(t *testing.T) { uploadStall(t, o) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request := func(method, url string, body io.Reader) *http.Request {
		r, err := http.NewRequestWithContext(ctx, method, url, body)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Run("opaque", func(t *testing.T) {
		payload := []byte(" { \"x\" : 1 }\n\x00\xff")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(b, payload) || r.RequestURI != "/a%2Fb?k=v%20x" || r.Header.Get("Authorization") != "Test local" || r.Header.Get("User-Agent") != "" || r.Header.Get("Accept-Encoding") != "" || strings.Join(r.Header.Values("X-Multi"), ",") != "a,b" {
				t.Errorf("rewritten %s %v %q %v", r.RequestURI, r.Header, b, err)
			}
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(307)
			w.Write(payload)
		}))
		defer srv.Close()
		r := request("POST", srv.URL+"/a%2Fb?k=v%20x", bytes.NewReader(payload))
		r.Header.Set("Authorization", "Test local")
		r.Header["X-Multi"] = []string{"a", "b"}
		resp, err := tr.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 307 || resp.Header.Get("Content-Encoding") != "gzip" || !bytes.Equal(b, payload) {
			t.Fatalf("%v %q %v", resp, b, err)
		}
	})
	t.Run("upload-sse-cancel", func(t *testing.T) {
		first := make(chan struct{})
		closed := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(closed)
			b := make([]byte, 3)
			if _, err := io.ReadFull(r.Body, b); err != nil || string(b) != "one" {
				t.Errorf("first %q %v", b, err)
				return
			}
			close(first)
			rest, err := io.ReadAll(r.Body)
			if err != nil || string(rest) != "two" {
				t.Errorf("rest %q %v", rest, err)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
		}))
		defer srv.Close()
		stream, stop := context.WithCancel(ctx)
		defer stop()
		reader, writer := io.Pipe()
		defer writer.Close()
		go func() {
			writer.Write([]byte("one"))
			select {
			case <-first:
			case <-stream.Done():
				return
			}
			writer.Write([]byte("two"))
			writer.Close()
		}()
		resp, err := tr.RoundTrip(request("POST", srv.URL, reader).WithContext(stream))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		br := bufio.NewReader(resp.Body)
		line, err := br.ReadString('\n')
		if line != "data: {}\n" || err != nil {
			t.Fatalf("%q %v", line, err)
		}
		stop()
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream not canceled")
		}
	})
	t.Run("websocket", func(t *testing.T) {
		tr := New(o)
		defer tr.CloseIdleConnections()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("User-Agent") != "" || r.Header.Get("X-Custom") != "value" {
				t.Errorf("headers: %v", r.Header)
			}
			w.Header().Set("X-Handshake", "ok")
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.CloseNow()
			typ, p, err := c.Read(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			c.Write(ctx, typ, p)
		}))
		defer srv.Close()
		dial, stop := context.WithCancel(ctx)
		c, resp, err := tr.Dial(dial, "ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"X-Custom": {"value"}})
		stop()
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		tr.Retire()()
		if resp.Header.Get("X-Handshake") != "ok" {
			t.Fatal(resp.Header)
		}
		if err := c.Write(ctx, websocket.MessageBinary, []byte{0, 255}); err != nil {
			t.Fatal(err)
		}
		typ, p, err := c.Read(ctx)
		if err != nil || typ != websocket.MessageBinary || !bytes.Equal(p, []byte{0, 255}) {
			t.Fatalf("%v %q %v", typ, p, err)
		}
	})
	t.Run("upgrade-rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
		defer srv.Close()
		_, resp, err := tr.Dial(ctx, srv.URL, nil)
		if resp != nil {
			defer resp.Body.Close()
		}
		if Classify(err) != Responded || resp == nil || resp.StatusCode != 401 {
			t.Fatalf("upgrade rejection %v %v", resp, err)
		}
	})
	t.Run("proxy", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			if r.Method != "CONNECT" || r.Host != "target.invalid:443" || r.Header.Get("Proxy-Authorization") != "Basic dTpw" {
				t.Errorf("unexpected tunnel %s %s %v", r.Method, r.Host, r.Header)
			}
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()
		opts := o
		opts.Proxy, _ = url.Parse(srv.URL)
		opts.Proxy.User = url.UserPassword("u", "p")
		client := New(opts)
		defer client.CloseIdleConnections()
		_, err := client.RoundTrip(request("GET", "https://target.invalid", nil))
		if attempts.Load() != 1 || Classify(err) != NotSent {
			t.Fatalf("proxy attempts %d, failure %v", attempts.Load(), err)
		}
	})
	t.Run("pool-scope", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.RemoteAddr) }))
		defer srv.Close()
		addr := func(client *Transport) string {
			resp, err := client.RoundTrip(request("GET", srv.URL, nil))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			p, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			return string(p)
		}
		opts := o
		opts.PoolScope = "different"
		other := New(opts)
		defer other.CloseIdleConnections()
		first := addr(tr)
		if first != addr(tr) || first == addr(other) {
			t.Fatal("wrong upstream connection reuse")
		}
	})
	t.Run("get-body-root-query", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, r.RequestURI+":")
			io.Copy(w, r.Body)
		}))
		defer srv.Close()
		resp, err := tr.RoundTrip(request("GET", srv.URL+"?sig=a%2Fb", io.NopCloser(strings.NewReader("abc"))))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || string(body) != "/?sig=a%2Fb:abc" {
			t.Fatalf("%q, %v", body, err)
		}
	})
	t.Run("ambiguous-reused-socket", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/warm" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			attempts.Add(1)
			c, _, _ := w.(http.Hijacker).Hijack()
			defer c.Close()
			io.WriteString(c, r.Header.Get("X-Interim"))
		}))
		defer srv.Close()
		warm := func() {
			resp, err := tr.RoundTrip(request("GET", srv.URL+"/warm", nil))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		}
		warm()
		_, err := tr.RoundTrip(request("GET", srv.URL, nil))
		if attempts.Load() != 1 || err == nil || Classify(err) != Uncertain {
			t.Fatalf("GET attempts=%d, %v", attempts.Load(), err)
		}
		warm()
		_, _, err = tr.Dial(ctx, srv.URL, nil)
		if attempts.Load() != 2 || err == nil || Classify(err) != Uncertain {
			t.Fatalf("WS attempts=%d, %v", attempts.Load(), err)
		}
		partial := request("POST", srv.URL, nil)
		partial.Header.Set("X-Interim", "HTTP/1.1 20")
		_, err = tr.RoundTrip(partial)
		if err == nil || Classify(err) != Uncertain {
			t.Fatalf("partial header: %v", err)
		}
	})
	t.Run("status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/upgrade" {
				w.WriteHeader(http.StatusSwitchingProtocols)
				return
			}
			if r.URL.Path == "/valid" {
				w.WriteHeader(599)
				return
			}
			w.WriteHeader(600)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
				t.Error("invalid response left open")
			}
		}))
		defer srv.Close()
		for _, path := range []string{"/", "/upgrade"} {
			resp, err := tr.RoundTrip(request("GET", srv.URL+path, nil))
			if resp != nil {
				resp.Body.Close()
				t.Fatalf("%s: unexpected status %d", path, resp.StatusCode)
			}
			if Classify(err) != Responded {
				t.Fatalf("%s: expected responded, got %v", path, err)
			}
		}
		resp, err := tr.RoundTrip(request("GET", srv.URL+"/valid", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 599 {
			t.Fatal(resp.StatusCode)
		}
	})
	t.Run("expired-before-send", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("expired lease reached upstream") }))
		defer srv.Close()
		req := request("POST", srv.URL, http.NoBody)
		_, err := tr.RoundTrip(req.WithContext(WithSendExpiry(ctx, time.Now())))
		if !errors.Is(err, ErrExpired) || Classify(err) != NotSent || errors.Is(err, ErrConnection) {
			t.Fatal(err)
		}
	})
	t.Run("states", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/partial" {
				w.Header().Set("Content-Length", "20")
				w.Write([]byte("short"))
				return
			}
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
		}))
		defer srv.Close()
		resp, err := tr.RoundTrip(request("GET", srv.URL+"/partial", nil))
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if Classify(err) != Responded {
			t.Fatalf("partial %v", err)
		}
		_, err = tr.RoundTrip(request("POST", srv.URL, nil))
		if err == nil || Classify(err) != Uncertain {
			t.Fatalf("dropped %v", err)
		}
		srv.Close()
		_, err = tr.RoundTrip(request("GET", srv.URL, nil))
		if Classify(err) != NotSent || !errors.Is(err, ErrConnection) {
			t.Fatalf("closed %v", err)
		}
	})
	t.Run("connect-timeout", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		opts := o
		opts.Connect, opts.Head = 250*time.Millisecond, 100*time.Millisecond
		client := New(opts)
		defer client.CloseIdleConnections()
		_, err = client.RoundTrip(request("GET", "https://"+l.Addr().String(), nil))
		var timeout net.Error
		if !errors.Is(err, ErrConnection) || !errors.As(err, &timeout) || !timeout.Timeout() || Classify(err) != NotSent {
			t.Fatal(err)
		}
	})
	t.Run("header-timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
		}))
		defer srv.Close()
		o.Head = 100 * time.Millisecond
		slow := New(o)
		defer slow.CloseIdleConnections()
		_, err := slow.RoundTrip(request("GET", srv.URL, nil))
		if !errors.Is(err, ErrHeaderTimeout) || !errors.Is(err, ErrUpstreamResponse) || !errors.Is(err, context.DeadlineExceeded) || Classify(err) != Uncertain {
			t.Fatalf("timeout %v", err)
		}
		o.Head = time.Second
		client := New(o)
		defer client.CloseIdleConnections()
		outer, stop := context.WithTimeout(ctx, 150*time.Millisecond)
		defer stop()
		_, err = client.RoundTrip(request("POST", srv.URL, strings.NewReader("payload")).WithContext(outer))
		if errors.Is(err, ErrUpstreamResponse) || Classify(err) != Uncertain || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("parent deadline: %v", err)
		}
	})
}

func freshConnection(t *testing.T, tr *Transport) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/probe" {
			w.Header().Set("Connection", "close")
		}
		io.WriteString(w, r.RemoteAddr)
	}))
	defer srv.Close()
	addr := func(ctx context.Context, path string) string {
		r, err := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	first := addr(t.Context(), "/")
	probe := addr(WithFreshConnection(t.Context()), "/probe")
	after := addr(t.Context(), "/")
	if first == probe || first != after {
		t.Fatalf("warm=%s probe=%s after=%s", first, probe, after)
	}
}

func preHeader(t *testing.T, tr *Transport) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/upload-reset" {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.(*net.TCPConn).SetLinger(0)
			c.Close()
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		c, _, _ := w.(http.Hijacker).Hijack()
		defer c.Close()
		switch r.URL.Path {
		case "/partial":
			io.WriteString(c, "HTTP/1.1 20")
		case "/invalid":
			io.WriteString(c, "invalid status\r\n\r\n")
		case "/reset":
			c.(*net.TCPConn).SetLinger(0)
		}
	}))
	defer srv.Close()
	send := func(path string, body io.Reader) error {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		r, err := http.NewRequestWithContext(ctx, "POST", srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tr.RoundTrip(r)
		return err
	}
	for _, path := range []string{"/eof", "/partial", "/invalid", "/reset"} {
		err := send(path, strings.NewReader("payload"))
		if Classify(err) != Uncertain || !errors.Is(err, ErrUpstreamResponse) {
			t.Errorf("%s: %v", path, err)
		}
	}
	err := send("/upload-reset", strings.NewReader(strings.Repeat("x", 8<<20)))
	if Classify(err) != Uncertain || !errors.Is(err, ErrUpstreamResponse) {
		t.Errorf("reset during upload: %v", err)
	}
	for _, cause := range []error{io.ErrUnexpectedEOF, context.DeadlineExceeded, &net.OpError{Op: "read", Net: "tcp", Err: net.ErrClosed}} {
		err := send("/local", iotest.ErrReader(cause))
		if err == nil || Classify(err) != Uncertain || errors.Is(err, ErrUpstreamResponse) {
			t.Errorf("local %v: %v", cause, err)
		}
	}
}

func TestRustIPCEOF(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "t.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, e := l.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 4096)
		c.Read(buf)
	}()
	r, _ := http.NewRequestWithContext(t.Context(), "GET", "http://localhost", nil)
	_, err = New(Options{Kind: Rust, Socket: socket}).RoundTrip(r)
	if err == nil || Classify(err) != Uncertain || errors.Is(err, ErrUpstreamResponse) {
		t.Fatal(err)
	}
}

func TestHTTP2UploadReset(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("want HTTP/2, got %s", r.Proto)
		}
		if _, err := io.CopyN(io.Discard, r.Body, 1024); err != nil {
			t.Error(err)
		}
		panic(http.ErrAbortHandler)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := New(Options{Head: time.Second})
	defer tr.CloseIdleConnections()
	tr.native.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	req, err := http.NewRequestWithContext(t.Context(), "POST", srv.URL, strings.NewReader(strings.Repeat("x", 8<<20)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = tr.RoundTrip(req)
	if Classify(err) != Uncertain || !errors.Is(err, ErrUpstreamResponse) {
		t.Fatalf("reset during HTTP/2 upload: %v", err)
	}
}
