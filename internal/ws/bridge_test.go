package ws_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/continuation"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/codex"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

const bridgeQuestion = `{"role":"user","content":"hi"}`
const bridgeAnswer = `{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}`

func bridgeRequest(t *testing.T, base string, tr *transport.Transport, items ...string) ws.BridgeRequest {
	t.Helper()
	in := provider.Input{Client: clientinfo.Client{Kind: clientinfo.Codex}, ID: uuid.NewString(), Credential: provider.Credential{ID: "11111111-1111-4111-8111-111111111111", Kind: "oauth", Token: "test", Data: codex.CredentialData{AccountID: "acct"}}, Base: base, Operation: "responses", Compression: "zstd", Headers: http.Header{"Session-Id": {"test-session"}}, Body: []byte(`{"model":"wire","stream":true,"input":[` + strings.Join(items, ",") + `]}`)}
	turn, err := (codex.Provider{}).PrepareTurn(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { turn.HTTP.Body.Close() })
	permit := func(context.Context) *ws.Error { return nil }
	return ws.BridgeRequest{Turn: turn, Mode: "auto", Key: &routing.Key{ID: "test-key"}, Candidate: &routing.Candidate{ID: "test-cap", Provider: "codex", Model: "wire"}, SessionDigest: [32]byte{1}, Dialer: tr, PermitDial: permit, Permit: permit, OnDispatch: func() {}}
}

func bridgeEvents(id, parent string) []string {
	return []string{`{"type":"response.created","response":{"id":"` + id + `"}}`, `{"type":"response.output_item.done","output_index":0,"item":` + bridgeAnswer + `}`, `{"type":"response.completed","response":{"id":"` + id + `","previous_response_id":` + parent + `,"output":[` + bridgeAnswer + `]}}`}
}

func publishBridge(t *testing.T, b *ws.BridgeTurn, events []string) bool {
	t.Helper()
	rec := continuation.NewRecorder(b.Full, b.Parent, false)
	for _, event := range events {
		if why := rec.Raw([]byte(event)); why != "" {
			t.Fatal(why)
		}
		rec.Delivered([]byte(event))
	}
	proof, id, why := rec.Finish(true)
	if why != "" {
		t.Fatal(why)
	}
	ok := b.Publish(proof, id)
	if b.Publish(proof, id) {
		t.Fatal("republished spent proof")
	}
	b.Discard()
	return ok
}

func TestBridgeGo(t *testing.T) { bridgeRounds(t, transport.Options{Kind: transport.Go}) }
func TestBridgeRust(t *testing.T) {
	bin := os.Getenv("GATEWAY_TRANSPORT_BIN")
	if bin == "" {
		t.Skip("set GATEWAY_TRANSPORT_BIN for Rust tunnel")
	}
	socket := filepath.Join(t.TempDir(), "ws.sock")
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
			t.Fatal("Rust socket unavailable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	bridgeRounds(t, transport.Options{Kind: transport.Rust, Socket: socket})
}

func bridgeRounds(t *testing.T, opts transport.Options) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	peers := make(chan *websocket.Conn, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("OpenAI-Beta") != "responses_websockets=2026-02-06" || r.URL.Path != "/responses" {
			t.Error("wrong handshake")
		}
		w.Header().Set("X-Request-Id", "first")
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		peers <- c
	}))
	defer srv.Close()
	opts.WSCompression = websocket.CompressionNoContextTakeover
	tr := transport.New(opts)
	defer tr.CloseIdleConnections()
	h := ws.New(ws.Config{MaxIdle: 2})
	defer h.Close()
	var peer *websocket.Conn
	var history []string
	var writes int
	for i, parent := range []string{"", "R1", "R2"} {
		question := fmt.Sprintf(`{"role":"user","content":"question %d"}`, i)
		history = append(history, question)
		req := bridgeRequest(t, srv.URL, tr, history...)
		req.OnDispatch = func() { writes++ }
		b, err := h.Bridge(ctx, req)
		if err != nil || b == nil {
			t.Fatal(err)
		}
		if !b.WS || b.Parent != parent {
			t.Fatalf("round %d: %v, parent=%q, reason=%s", i, err, b.Parent, b.Reason)
		}
		defer b.Discard()
		if i == 0 {
			select {
			case peer = <-peers:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			defer peer.CloseNow()
		}
		if (i == 0) != (b.Header.Get("X-Request-Id") == "first") {
			t.Fatal("handshake leaked across turns")
		}
		_, frame, err := peer.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Parent string `json:"previous_response_id"`
			Input  []json.RawMessage
		}
		if json.Unmarshal(frame, &c) != nil || c.Parent != parent || len(c.Input) != 1 || !strings.Contains(string(c.Input[0]), fmt.Sprintf("question %d", i)) {
			t.Fatal(string(frame))
		}
		events := bridgeEvents(fmt.Sprintf("R%d", i+1), []string{"null", `"R1"`, `"R2"`}[i])
		for _, event := range events {
			if err = peer.Write(ctx, websocket.MessageText, []byte(event)); err != nil {
				t.Fatal(err)
			}
			data, err := b.Read(ctx)
			if err != nil || string(data) != event {
				t.Fatalf("read: %s %v", data, err)
			}
		}
		if !publishBridge(t, b, events) {
			t.Fatal("publish")
		}
		history = append(history, bridgeAnswer)
	}
	stats := h.BridgeStats()
	if writes != 3 || stats.WSUpgradeTotal != 1 || stats.WSFullTotal != 1 || stats.WSDeltaTotal != 2 || stats.Idle != 1 || stats.InFlight != 0 {
		t.Fatal(stats)
	}
	t.Logf("%s: %+v", opts.Kind, stats)
	if cleanup := h.Reconcile(&routing.Snapshot{Generation: 1}); cleanup != nil {
		cleanup()
	}
	if h.BridgeStats().Idle != 0 {
		t.Fatal("retired scope still idle")
	}
}

func TestBridgeObserve(t *testing.T) {
	var calls atomic.Int32
	events := bridgeEvents("R1", "null")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" {
			t.Error(r.Method)
		}
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer srv.Close()
	tr := transport.New(transport.Options{})
	defer tr.CloseIdleConnections()
	h := ws.New(ws.Config{MaxIdle: 2})
	defer h.Close()
	for _, history := range [][]string{{bridgeQuestion}, {bridgeQuestion, bridgeAnswer, bridgeQuestion}} {
		a := bridgeRequest(t, srv.URL, tr, history...)
		a.Mode = "observe"
		b, err := h.Bridge(t.Context(), a)
		if err != nil || b == nil || b.WS || b.Parent != "" {
			t.Fatal(err)
		}
		b.HTTPStart()
		res, err := tr.RoundTrip(a.Turn.HTTP)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "response.completed") {
			t.Fatal("missing completion")
		}
		if !publishBridge(t, b, events) {
			t.Fatal("missing shadow")
		}
	}
	s := h.BridgeStats()
	if calls.Load() != 2 || s.HTTPFullTotal != 2 || s.ShadowEntries != 1 || s.Idle != 0 || s.WouldDeltaTotal != 1 || s.WSUpgradeTotal != 0 {
		t.Fatal(s)
	}
	t.Logf("observe: %+v", s)
}

func TestBridgeExclusiveCheckoutAndInvalidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	frames := make(chan string, 3)
	events := bridgeEvents("R1", "null")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		for {
			_, frame, err := c.Read(ctx)
			if err != nil {
				return
			}
			frames <- string(frame)
			for _, event := range events {
				if c.Write(ctx, websocket.MessageText, []byte(event)) != nil {
					return
				}
			}
		}
	}))
	defer srv.Close()
	tr := transport.New(transport.Options{})
	defer tr.CloseIdleConnections()
	h := ws.New(ws.Config{MaxIdle: 2})
	defer h.Close()
	a := bridgeRequest(t, srv.URL, tr, bridgeQuestion)
	initial, err := h.Bridge(ctx, a)
	if err != nil || initial == nil || !initial.WS {
		t.Fatal(err)
	}
	for _, event := range events {
		data, err := initial.Read(ctx)
		if err != nil || string(data) != event {
			t.Fatal(err)
		}
	}
	if !publishBridge(t, initial, events) {
		t.Fatal("publish")
	}
	<-frames
	held := bridgeRequest(t, srv.URL, tr, bridgeQuestion, bridgeAnswer, bridgeQuestion)
	entered, release := make(chan struct{}), make(chan struct{})
	held.Permit = func(context.Context) *ws.Error {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	type result struct {
		turn *ws.BridgeTurn
		err  error
	}
	done := make(chan result, 1)
	go func() { turn, err := h.Bridge(ctx, held); done <- result{turn, err} }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	branch, err := h.Bridge(ctx, bridgeRequest(t, srv.URL, tr, bridgeQuestion, bridgeAnswer, bridgeQuestion))
	if err != nil || branch == nil || !branch.WS || branch.Parent != "" {
		t.Fatal("second caller borrowed the same tip", err)
	}
	defer branch.Discard()
	select {
	case data := <-frames:
		if strings.Contains(data, "previous_response_id") {
			t.Fatal(data)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if cleanup := h.Reconcile(&routing.Snapshot{Generation: 1}); cleanup != nil {
		cleanup()
	}
	close(release)
	pending := <-done
	if pending.err != nil || pending.turn == nil || pending.turn.WS || !pending.turn.Permitted || pending.turn.Parent != "" || pending.turn.Reason != "expired" {
		t.Fatal("stale holder crossed send boundary", pending.err)
	}
	pending.turn.Discard()
	for _, event := range events {
		data, err := branch.Read(ctx)
		if err != nil || string(data) != event {
			t.Fatal(err)
		}
	}
	if publishBridge(t, branch, events) || h.BridgeStats().Idle != 0 || h.BridgeStats().WSDeltaTotal != 0 {
		t.Fatal("retired branch published a tip")
	}
	reasons := h.BridgeStats().ReasonsTotal
	if branch.FinishReason != "park_expired" || reasons["park_expired"] != 1 || reasons["output_unproven"] != 0 {
		t.Fatalf("retired proof: finish=%s reasons=%v", branch.FinishReason, reasons)
	}
}
