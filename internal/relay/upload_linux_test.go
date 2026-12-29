package relay_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

func TestUploadTimeoutHTTP1(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	s.UploadIdleTimeout = 120 * time.Millisecond
	s.ImageDir = t.TempDir()
	check(t, os.Chmod(s.ImageDir, 0700))
	h := s.Handler()
	t.Cleanup(s.Close)
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	check(t, err)
	frame := enc.EncodeAll([]byte(legalInput(inputSize)), nil)
	enc.Close()
	edit := strings.NewReplacer("/v1/responses", "/v1/images/edits", "application/json", "multipart/form-data; boundary=x").Replace(uploadHeaders)
	cases := []struct{ name, request string }{
		{"first-byte", uploadHeaders + "Accept-Encoding: gzip\r\nContent-Length: 32\r\n\r\n"},
		{"chunked", uploadHeaders + "Transfer-Encoding: chunked\r\n\r\n1\r\nx\r\n"},
		{"trailer-crlf", uploadHeaders + "Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n"},
		{"trailer-field", uploadHeaders + "Transfer-Encoding: chunked\r\nTrailer: X-Test\r\n\r\n2\r\n{}\r\n0\r\nX-Test: 1\r\n"},
		{"zstd", uploadHeaders + fmt.Sprintf("Transfer-Encoding: chunked\r\nContent-Encoding: zstd\r\n\r\n%x\r\n%s\r\n", len(frame), frame)},
		{"multipart", edit + "Content-Length: 32\r\n\r\n--x\r\n"},
	}
	t.Run("cases", func(t *testing.T) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				c, closed := uploadSocket(t, h)
				start := time.Now()
				check(t, c.SetReadDeadline(start.Add(time.Second)))
				_, err := io.WriteString(c, tc.request)
				check(t, err)
				res, err := http.ReadResponse(bufio.NewReader(c), nil)
				check(t, err)
				defer res.Body.Close()
				data, err := io.ReadAll(res.Body)
				check(t, err)
				elapsed := time.Since(start)
				if res.StatusCode != 408 || !res.Close || !strings.Contains(string(data), `"code":"request_body_timeout"`) || elapsed < s.UploadIdleTimeout {
					t.Fatal(res.Status, elapsed, string(data))
				}
				select {
				case <-closed:
					t.Logf("%s in %v closed in %v", res.Status, elapsed, time.Since(start))
				case <-time.After(time.Second):
					t.Fatal("server did not close")
				}
			})
		}
	})
	l := s.Load()
	sp := s.ImageSpool.Stats(s.ImageDir)
	inputUsage(t, s, 0, len(cases), 0)
	var pending int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_intents`).Scan(&pending))
	if l.UploadTimeouts != uint64(len(cases)) || l.Routing.InFlight != 0 || l.Routed != 0 || l.Ledger.Committed != 0 || pending != 0 || sp.Active != 0 || sp.Bytes != 0 || sp.Written == 0 || sp.Failures != 0 {
		t.Fatal(l, sp, pending)
	}
}

func TestUploadTimeoutHTTP2(t *testing.T) {
	t.Parallel()
	earlyHTTP2(t, func(t *testing.T, url string) *relay.Service {
		s := publicationService(t, url)
		s.UploadIdleTimeout = 120 * time.Millisecond
		return s
	}, "408", "request_body_timeout")
}

func TestUploadProgress(t *testing.T) {
	t.Parallel()
	for _, proto := range []int{1, 2} {
		t.Run(fmt.Sprint(proto), func(t *testing.T) {
			t.Parallel()
			const idle = 300 * time.Millisecond
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, createdSSE)
				w.(http.Flusher).Flush()
				select {
				case <-time.After(2 * idle):
					io.WriteString(w, finalSSE)
				case <-r.Context().Done():
					t.Error("long SSE canceled")
				}
			}))
			defer mock.Close()
			s := publicationService(t, mock.URL)
			s.UploadIdleTimeout = idle
			h := s.Handler()
			defer s.Close()
			read := make(chan struct{}, 8)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.TeeReader(r.Body, readSignal{read}), r.Body}
				h.ServeHTTP(w, r)
			}))
			srv.EnableHTTP2 = proto == 2
			srv.StartTLS()
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			pr, pw := io.Pipe()
			defer pr.Close()
			defer pw.Close()
			req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/v1/responses", pr)
			check(t, err)
			req.Header.Set("Authorization", "Bearer local-parity-only")
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer pw.Close()
				for _, part := range []string{"{", " "} {
					if _, err := io.WriteString(pw, part); err != nil {
						return
					}
					select {
					case <-read:
					case <-ctx.Done():
						return
					}
					select {
					case <-time.After(2 * idle / 3):
					case <-ctx.Done():
						return
					}
				}
				io.WriteString(pw, `"model":"client-model","input":"hi","stream":true}`)
			}()
			defer func() { cancel(); pr.Close(); <-done }()
			start := time.Now()
			res, err := srv.Client().Do(req)
			check(t, err)
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			check(t, err)
			t.Logf("%s %s elapsed=%v", res.Proto, res.Status, time.Since(start))
			if res.ProtoMajor != proto || res.StatusCode != 200 || string(b) != createdSSE+finalSSE {
				t.Fatal(res.Status, string(b))
			}
			srv.Close()
			check(t, s.Drain(t.Context()))
			inputUsage(t, s, 0, 1, 0)
			if l := s.Load(); l.UploadTimeouts != 0 || l.Ledger.Committed != 1 {
				t.Fatal(l)
			}
		})
	}
}

type readSignal struct{ read chan struct{} }

func (w readSignal) Write(b []byte) (int, error) { w.read <- struct{}{}; return len(b), nil }

type deadlineTrace struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineTrace) SetReadDeadline(d time.Time) error {
	w.deadlines = append(w.deadlines, d)
	return nil
}

func TestUploadWireDeadline(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	h := s.Handler()
	defer s.Close()
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	check(t, err)
	frame := enc.EncodeAll([]byte(strings.Repeat(" ", 4<<20)), nil)
	enc.Close()
	const hard = 10 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), hard)
	defer cancel()
	end, _ := ctx.Deadline()
	reads := make(chan struct{}, 128)
	r := inputRequest(io.TeeReader(strings.NewReader(string(frame)), readSignal{reads})).WithContext(ctx)
	r.Header.Set("Content-Encoding", "zstd")
	w := &deadlineTrace{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(w, r)
	var renewals int
	for _, d := range w.deadlines {
		if d.IsZero() {
			continue
		}
		if !d.Equal(end) {
			t.Fatal("exceeded hard deadline", d, end)
		}
		renewals++
	}
	t.Logf("%d encoded bytes, %d wire reads, %d deadline settings", len(frame), len(reads), renewals)
	if w.Code != 400 || renewals != len(reads)+1 || !w.deadlines[len(w.deadlines)-1].IsZero() {
		t.Fatal(w.Code, w.deadlines)
	}
}

func TestUploadHalfClose(t *testing.T) {
	t.Parallel()
	s := publicationService(t, "http://127.0.0.1:1")
	h := s.Handler()
	t.Cleanup(s.Close)
	for _, tc := range []struct{ name, body, code string }{
		{"identity", "Content-Length: 128\r\n\r\n{", "invalid_request"},
		{"chunk", "Transfer-Encoding: chunked\r\n\r\n1\r\n{\r\n", "invalid_request"},
		{"trailer", "Transfer-Encoding: chunked\r\n\r\n1\r\n{\r\n0\r\n", "invalid_request"},
		{"zstd", "Content-Encoding: zstd\r\nContent-Length: 40\r\n\r\n\x28\xb5\x2f", "request_content_encoding_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := uploadSocket(t, h)
			check(t, c.SetReadDeadline(time.Now().Add(time.Second)))
			_, err := io.WriteString(c, uploadHeaders+"Accept-Encoding: gzip\r\n"+tc.body)
			check(t, err)
			check(t, c.(*net.TCPConn).CloseWrite())
			res, err := http.ReadResponse(bufio.NewReader(c), nil)
			check(t, err)
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			check(t, err)
			if res.StatusCode != 400 || !res.Close || !strings.Contains(string(b), `"code":"`+tc.code+`"`) {
				t.Fatal(res.Status, string(b))
			}
		})
	}
	if l := s.Load(); l.UploadTimeouts != 0 || l.Routing.InputBytes != 0 || l.Routing.InFlight != 0 || l.Ledger.Committed != 0 {
		t.Fatal(l)
	}
}
