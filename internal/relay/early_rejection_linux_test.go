package relay_test

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/relay"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const uploadHeaders = "POST /v1/responses HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer local-parity-only\r\nContent-Type: application/json\r\n"

func uploadSocket(t *testing.T, h http.Handler) (net.Conn, <-chan struct{}) {
	t.Helper()
	closed := make(chan struct{})
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			close(closed)
		}
	}
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	c, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), time.Second)
	check(t, err)
	t.Cleanup(func() { c.Close() })
	check(t, c.SetDeadline(time.Now().Add(15*time.Second)))
	return c, closed
}

func keyLimitedService(t *testing.T, base string) *relay.Service {
	s := publicationService(t, base)
	s.Runtime.Current().Authenticate("local-parity-only").Concurrent = 1
	return s
}

func TestEarlyRejectionHTTP1(t *testing.T) {
	t.Parallel()
	t.Run("key", func(t *testing.T) { t.Parallel(); earlyHTTP1(t, keyLimitedService, 429, "concurrent_limit_exceeded") })
	t.Run("instance", func(t *testing.T) { t.Parallel(); earlyHTTP1(t, singleSlotService, 503, "gateway_busy") })
}

func earlyHTTP1(t *testing.T, service func(*testing.T, string) *relay.Service, status int, code string) {
	s := service(t, "http://127.0.0.1:1")
	s.Runtime.Current().Settings.Limits.Body = 32
	h := s.Handler()
	t.Cleanup(s.Close)
	rejected := func(t *testing.T, request string, status int, code string) {
		t.Helper()
		c, closed := uploadSocket(t, h)
		start := time.Now()
		check(t, c.SetReadDeadline(start.Add(time.Second)))
		_, err := io.WriteString(c, uploadHeaders+request)
		check(t, err)
		r := bufio.NewReader(c)
		_, err = r.Peek(1)
		check(t, err)
		first := time.Since(start)
		res, err := http.ReadResponse(r, nil)
		check(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		check(t, err)
		if res.StatusCode != status || !res.Close || !strings.Contains(string(data), code) {
			t.Fatalf("%s close=%t body=%s", res.Status, res.Close, data)
		}
		select {
		case <-closed:
			t.Logf("%s first=%v closed=%v", res.Status, first, time.Since(start))
		case <-time.After(time.Second):
			t.Fatalf("%s first=%v but server never closed", res.Status, first)
		}
	}
	c, _ := uploadSocket(t, h)
	_, err := io.WriteString(c, uploadHeaders+"Content-Length: 2\r\nExpect: 100-continue\r\n\r\n")
	check(t, err)
	r := bufio.NewReader(c)
	expect := func(status int) {
		t.Helper()
		res, err := http.ReadResponse(r, nil)
		check(t, err)
		defer res.Body.Close()
		_, err = io.Copy(io.Discard, res.Body)
		check(t, err)
		if res.StatusCode != status || res.Close {
			t.Fatalf("%s close=%t, want %d keep-alive", res.Status, res.Close, status)
		}
	}
	expect(100)
	for _, tc := range []struct{ name, request string }{
		{"length", "Content-Length: 32\r\n\r\nx"},
		{"chunked", "Transfer-Encoding: chunked\r\n\r\n1\r\nx\r\n"},
		{"expect", "Content-Length: 32\r\nExpect: 100-continue\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) { rejected(t, tc.request, status, code) })
	}
	_, err = io.WriteString(c, "{}")
	check(t, err)
	expect(400)
	_, err = io.WriteString(c, "GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n")
	check(t, err)
	expect(204)
	t.Run("partial", func(t *testing.T) {
		rejected(t, "Transfer-Encoding: chunked\r\n\r\n21\r\n"+strings.Repeat("x", 33)+"\r\n", 413, "request_too_large")
	})
	t.Run("negotiation", func(t *testing.T) {
		rejected(t, "Accept-Encoding: *;q=0\r\nContent-Length: 32\r\n\r\nx", 406, "")
	})
}

func TestShutdownDuringUpload(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	c, closed := uploadSocket(t, s.Handler())
	_, err := io.WriteString(c, uploadHeaders+"Content-Length: 32\r\nExpect: 100-continue\r\n\r\nx")
	check(t, err)
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	check(t, err)
	defer res.Body.Close()
	if res.StatusCode != 100 {
		t.Fatal(res.Status)
	}
	s.Close()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("forced shutdown waited for an incomplete upload")
	}
	if l := s.Load(); l.UploadTimeouts != 0 || l.Routing.InputBytes != 0 || l.Routing.InFlight != 0 {
		t.Fatal(l)
	}
}

func TestEarlyRejectionHTTP2(t *testing.T) {
	t.Parallel()
	t.Run("key", func(t *testing.T) { earlyHTTP2(t, keyLimitedService, "429", "concurrent_limit_exceeded") })
	t.Run("instance", func(t *testing.T) { earlyHTTP2(t, singleSlotService, "503", "gateway_busy") })
}

func earlyHTTP2(t *testing.T, service func(*testing.T, string) *relay.Service, status, code string) {
	ready, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(ready)
		select {
		case <-resume:
		case <-r.Context().Done():
			t.Error("sibling canceled")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"survived","usage":{"input_tokens":4,"output_tokens":1}}`)
	}))
	t.Cleanup(mock.Close)
	s := service(t, mock.URL)
	c, _ := uploadSocket(t, s.Handler())
	t.Cleanup(s.Close)
	_, err := io.WriteString(c, http2.ClientPreface)
	check(t, err)
	f := http2.NewFramer(c, c)
	f.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	check(t, f.WriteSettings())
	send := func(id uint32, body string, size int) {
		t.Helper()
		var b bytes.Buffer
		enc := hpack.NewEncoder(&b)
		for _, field := range []hpack.HeaderField{
			{Name: ":method", Value: "POST"}, {Name: ":scheme", Value: "http"},
			{Name: ":authority", Value: "localhost"}, {Name: ":path", Value: "/v1/responses"},
			{Name: "authorization", Value: "Bearer local-parity-only"}, {Name: "content-type", Value: "application/json"},
			{Name: "content-length", Value: fmt.Sprint(size)},
		} {
			check(t, enc.WriteField(field))
		}
		check(t, f.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: b.Bytes(), EndHeaders: true}))
		check(t, f.WriteData(id, len(body) == size, []byte(body)))
	}
	response := func(id uint32, status, contains string) {
		t.Helper()
		var body strings.Builder
		var got string
		for {
			frame, err := f.ReadFrame()
			check(t, err)
			if frame.Header().StreamID == 0 {
				continue
			}
			if rst, ok := frame.(*http2.RSTStreamFrame); ok {
				if id == 1 && rst.StreamID == 3 && rst.ErrCode == http2.ErrCodeStreamClosed {
					continue
				}
				t.Fatalf("unexpected reset on stream %d: %v", rst.StreamID, rst.ErrCode)
			}
			if frame.Header().StreamID != id {
				t.Fatalf("unexpected frame: %v", frame)
			}
			switch v := frame.(type) {
			case *http2.MetaHeadersFrame:
				got = v.PseudoValue("status")
				for _, field := range v.Fields {
					if field.Name == "connection" {
						t.Fatal("HTTP/2 connection header")
					}
				}
			case *http2.DataFrame:
				body.Write(v.Data())
				if v.StreamEnded() {
					if got != status || !strings.Contains(body.String(), contains) {
						t.Fatalf("stream %d: %s %s", id, got, body.String())
					}
					return
				}
			}
		}
	}
	const body = `{"model":"client-model","input":"hi"}`
	send(1, body, len(body))
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("sibling never reached upstream")
	}
	start := time.Now()
	check(t, c.SetReadDeadline(start.Add(time.Second)))
	send(3, "x", 32)
	response(3, status, code)
	frame, err := f.ReadFrame()
	check(t, err)
	rst, ok := frame.(*http2.RSTStreamFrame)
	if !ok || rst.StreamID != 3 || rst.ErrCode != http2.ErrCodeNo {
		t.Fatalf("expected server to end upload, got %v", frame)
	}
	t.Logf("%s and server reset in %v", status, time.Since(start))
	check(t, c.SetReadDeadline(time.Now().Add(3*time.Second)))
	release()
	response(1, "200", "survived")
}
