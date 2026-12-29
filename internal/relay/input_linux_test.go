package relay_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/relay"
)

const inputSize = 128 << 10

func legalInput(n int) string {
	const model = `{"model":"client-model","input":"hi"}`
	return model + strings.Repeat(" ", n-len(model))
}

func inputRequest(b io.Reader) *http.Request {
	r := httptest.NewRequest("POST", "/v1/responses", b)
	r.Header.Set("Authorization", "Bearer local-parity-only")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func inputUsage(t *testing.T, s *relay.Service, held int64, rpm int, refused uint64) {
	t.Helper()
	l := s.Load().Routing
	t.Logf("input=%d/%d rpm=%d refused=%d in-flight=%d", l.InputBytes, l.MaxInputBytes, l.Requests, l.RejectedInput, l.InFlight)
	if l.InputBytes != held || l.Requests != rpm || l.RejectedInput != refused || l.Cooling != 0 {
		t.Fatalf("want input=%d rpm=%d refused=%d, got %+v", held, rpm, refused, l)
	}
}

func inputPost(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestInputIdentity(t *testing.T) {
	t.Parallel()
	var u numberedUpstream
	u.token.Store("local-mock-only")
	s := poolService(t, u.server(t, &u).URL)
	s.Runtime.Current().Settings.Limits.Body = inputSize
	s.Runtime.State().SetInputLimit(inputSize)
	h := s.Handler()
	t.Cleanup(s.Close)
	ready, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	r := inputRequest(io.MultiReader(strings.NewReader("{"), &heldBody{strings.NewReader(legalInput(inputSize)[1:]), ready, resume})).WithContext(ctx)
	r.ContentLength = inputSize
	go func() { defer close(done); inputPost(h, r) }()
	abort := sync.OnceFunc(func() { cancel(); close(resume); <-done })
	defer abort()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("no read")
	}
	over := inputPost(h, inputRequest(strings.NewReader(legalInput(inputSize+1))))
	if over.Code != 413 || !strings.Contains(over.Body.String(), "request_too_large") {
		t.Fatal(over.Code, over.Body)
	}
	c, closed := uploadSocket(t, h)
	start := time.Now()
	check(t, c.SetReadDeadline(start.Add(time.Second)))
	_, err := io.WriteString(c, uploadHeaders+"Content-Length: 37\r\nExpect: 100-continue\r\n\r\n")
	check(t, err)
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	check(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	check(t, err)
	if res.StatusCode != 503 || !res.Close || !bytes.Contains(data, []byte(`"code":"gateway_busy"`)) {
		t.Fatal(res.Status, string(data))
	}
	t.Logf("before 100 Continue: %s in %v", res.Status, time.Since(start))
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("rejected upload still open")
	}
	inputUsage(t, s, inputSize, 1, 1)
	abort()
	inputUsage(t, s, 0, 1, 1)
	var intents int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM request_intents`).Scan(&intents))
	if intents != 0 || u.calls.Load() != 0 || s.Load().Ledger.Committed != 0 {
		t.Fatal(intents, s.Load())
	}
	w := inputPost(h, inputRequest(strings.NewReader(legalInput(inputSize))))
	check(t, s.Drain(t.Context()))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"resp_`) || u.calls.Load() != 1 || s.Load().Ledger.Committed != 1 {
		t.Fatal(w.Code, w.Body, s.Load())
	}
	inputUsage(t, s, 0, 2, 1)
}

func TestInputStreaming(t *testing.T) {
	t.Parallel()
	t.Run("chunked", func(t *testing.T) {
		streamingInput(t, func(b string) []byte { return []byte(b) }, func(b []byte) *http.Request {
			r := inputRequest(bytes.NewReader(b))
			r.ContentLength = -1
			r.TransferEncoding = []string{"chunked"}
			return r
		})
	})
	t.Run("zstd", func(t *testing.T) {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
		check(t, err)
		defer enc.Close()
		streamingInput(t, func(b string) []byte { return enc.EncodeAll([]byte(b), nil) }, func(b []byte) *http.Request {
			r := inputRequest(bytes.NewReader(b))
			r.Header.Set("Content-Encoding", "zstd")
			return r
		})
	})
}

func streamingInput(t *testing.T, encode func(string) []byte, request func([]byte) *http.Request) {
	var u numberedUpstream
	u.token.Store("local-mock-only")
	atUpstream, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	mock := u.server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		first.Do(func() { close(atUpstream); <-release })
		u.ServeHTTP(w, r)
	}))
	s := poolService(t, mock.URL)
	s.Runtime.Current().Settings.Limits.Body = inputSize
	s.Runtime.State().SetInputLimit(inputSize)
	h := s.Handler()
	t.Cleanup(s.Close)
	makeReq := func(n int) *http.Request { return request(encode(legalInput(n))) }
	over := inputPost(h, makeReq(inputSize+1))
	if over.Code != 413 || !strings.Contains(over.Body.String(), "request_too_large") {
		t.Fatal(over.Code, over.Body)
	}
	inputUsage(t, s, 0, 1, 0)
	const half = inputSize / 2
	req := makeReq(half)
	t.Logf("wire=%d decoded=%d", req.ContentLength, half)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { defer close(done); done <- inputPost(h, req) }()
	resume := sync.OnceFunc(func() { close(release) })
	defer func() { resume(); <-done }()
	select {
	case <-atUpstream:
	case w := <-done:
		t.Fatal(w.Code, w.Body)
	case <-time.After(3 * time.Second):
		t.Fatal("no upstream")
	}
	inputUsage(t, s, half, 2, 0)
	expectBusy(t, inputPost(h, makeReq(half+1)))
	inputUsage(t, s, half, 3, 1)
	resume()
	w := <-done
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"resp_`) {
		t.Fatal(w.Code, w.Body)
	}
	inputUsage(t, s, 0, 3, 1)
	ready, cont, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	part := encode(legalInput(half))
	tail := encode(strings.Repeat(" ", half))
	cut := request(append(part, tail...)).WithContext(ctx)
	cut.Body = io.NopCloser(io.MultiReader(bytes.NewReader(part), &heldBody{bytes.NewReader(tail), ready, cont}))
	go func() { defer close(stopped); inputPost(h, cut) }()
	abort := sync.OnceFunc(func() { cancel(); close(cont); <-stopped })
	defer abort()
	select {
	case <-ready:
	case <-stopped:
		t.Fatal("stopped before second chunk")
	case <-time.After(3 * time.Second):
		t.Fatal("second read stalled")
	}
	inputUsage(t, s, half, 4, 1)
	abort()
	inputUsage(t, s, 0, 4, 1)
	w = inputPost(h, makeReq(inputSize))
	check(t, s.Drain(t.Context()))
	if w.Code != 200 || u.calls.Load() != 2 || s.Load().Ledger.Committed != 2 || s.Load().Routing.InFlight != 0 {
		t.Fatal(w.Code, w.Body, s.Load())
	}
	inputUsage(t, s, 0, 5, 1)
}
