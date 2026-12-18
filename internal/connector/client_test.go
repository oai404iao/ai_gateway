package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFrames(t *testing.T) {
	var b bytes.Buffer
	for _, v := range []string{"a", "b"} {
		if write(&b, data, []byte(v)) != nil {
			t.Fatal()
		}
	}
	for _, v := range []string{"a", "b"} {
		k, p, e := read(&b)
		if e != nil || k != data || string(p) != v {
			t.Fatal(e)
		}
	}
	if _, _, e := read(bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff, 8})); e == nil {
		t.Fatal("length")
	}
}
func TestConnector(t *testing.T) {
	path := os.Getenv("GATEWAY_TEST_CONNECTOR")
	if path == "" {
		t.Skip("requires prebuilt connector")
	}
	bin, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if bad, err := New(ctx, path, strings.Repeat("0", 64)); err == nil {
		bad.Close()
		t.Fatal("connector accepted a mismatched digest")
	}
	c, e := New(ctx, path, fmt.Sprintf("%x", sha256.Sum256(bin)))
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("wrong auth")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return
		}
		io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}}\n\n")
	}))
	defer mock.Close()
	r := Request{ID: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", Attempt: 1, Operation: "responses", Base: mock.URL, Token: "synthetic", Metadata: map[string]any{"credential_id": "bbbbbbbb-bbbb-4bbb-abbb-bbbbbbbbbbbb"}, Body: []byte(`{"model":"test","input":[],"stream":true}`)}
	res, e := c.Do(ctx, r)
	if e != nil {
		t.Fatal(e)
	}
	if e = c.cmd.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	if _, err := io.ReadAll(res.Body); !errors.Is(err, ErrUncertain) {
		t.Fatalf("lost dispatched stream: %v", err)
	}
	res.Body.Close()
	select {
	case <-c.done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if calls.Load() != 1 {
		t.Fatal("uncertain dispatch was retried")
	}
	time.Sleep(time.Until(c.retry))
	r.ID = "cccccccc-cccc-4ccc-accc-cccccccccccc"
	res, e = c.Do(ctx, r)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	v, e := io.ReadAll(res.Body)
	if e != nil || !strings.Contains(string(v), "response.completed") || res.Body.(*Stream).Facts.Usage == nil {
		t.Fatal(e, res.Body.(*Stream).Facts)
	}
}

func TestObservationError(t *testing.T) {
	facts, err := parse([]byte(`{"error":{"code":"overloaded","summary":"Server overloaded.\n\n{\"error\": {}}"}}`))
	if err != nil || facts.ErrorCode != "overloaded" || !strings.HasPrefix(facts.ErrorSummary, "Server overloaded.") {
		t.Fatal(facts, err)
	}
	for _, data := range []string{`{"error":{"code":"bad\ncode"}}`, `{"error":{"summary":"\u0000"}}`, `{"error":{"summary":"` + strings.Repeat("x", 16385) + `"}}`} {
		if _, err := parse([]byte(data)); !errors.Is(err, ErrProtocol) {
			t.Fatal("invalid error accepted")
		}
	}
}
