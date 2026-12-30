package sessionmap_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/sessionmap"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func openTestDB(t *testing.T) (*sql.DB, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dsn := "sqlite://" + filepath.Join(dir, "db")
	db, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	credA := uuid.NewString()
	credB := uuid.NewString()
	for _, id := range []string{credA, credB} {
		_, err := db.ExecContext(t.Context(),
			`INSERT INTO upstream_credentials (id, name, kind, secret, allowed_base_urls, enabled, provider_kind)
			 VALUES ($1, 'cred', 'bearer', 'sk-test', '["https://api.example.test"]', 1, 'codex')`, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	return db, dsn, credA, credB
}

func TestResolveCredentialIsolationAndRestartPersistence(t *testing.T) {
	t.Parallel()
	db, dsn, credA, credB := openTestDB(t)
	s := sessionmap.NewStore(db)
	ctx := t.Context()

	k := sessionmap.Key{Type: sessionmap.TypeSession, ClientID: "019abcde-1111-7000-8000-123456789abc"}
	mA1, err := s.Resolve(ctx, credA, []sessionmap.Key{k})
	if err != nil {
		t.Fatal(err)
	}
	mB1, err := s.Resolve(ctx, credB, []sessionmap.Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if mA1[k] == "" || mB1[k] == "" || mA1[k] == k.ClientID || mA1[k] == mB1[k] {
		t.Fatalf("expected distinct derived IDs per credential, got A=%q B=%q", mA1[k], mB1[k])
	}

	// Reopen DB to simulate Gateway restart.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	s2 := sessionmap.NewStore(db2)
	mA2, err := s2.Resolve(ctx, credA, []sessionmap.Key{k})
	if err != nil {
		t.Fatal(err)
	}
	if mA2[k] != mA1[k] {
		t.Fatalf("expected mapping to persist across restart: before=%q after=%q", mA1[k], mA2[k])
	}
}

func TestResolveConcurrentFirstCreateConverges(t *testing.T) {
	t.Parallel()
	db, _, credA, _ := openTestDB(t)
	s := sessionmap.NewStore(db)
	ctx := t.Context()

	k := sessionmap.Key{Type: sessionmap.TypeSession, ClientID: "concurrent-session-1"}
	const workers = 12
	results := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			m, err := s.Resolve(ctx, credA, []sessionmap.Key{k})
			errs[idx] = err
			if err == nil {
				results[idx] = m[k]
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
		if results[i] == "" || results[i] != results[0] {
			t.Fatalf("worker %d got %q, want %q", i, results[i], results[0])
		}
	}
}

func TestResolveRejectsSoftDeletedCredential(t *testing.T) {
	t.Parallel()
	db, _, id, _ := openTestDB(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE upstream_credentials SET deleted_at=ag_now(), enabled=false, secret=NULL WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	_, err := sessionmap.NewStore(db).Resolve(t.Context(), id, []sessionmap.Key{{Type: sessionmap.TypeSession, ClientID: "stale"}})
	if !errors.Is(err, sessionmap.ErrUnavailable) {
		t.Fatalf("stale Resolve returned %v", err)
	}
}

func TestRewritePiAndOpenCodeRelationships(t *testing.T) {
	t.Parallel()
	db, _, credA, _ := openTestDB(t)
	s := sessionmap.NewStore(db)
	ctx := t.Context()

	// Pi: session-id, x-client-request-id, prompt_cache_key share one session ID.
	const piSession = "01900000-1111-7000-8000-000000000001"
	piHeaders := http.Header{
		"Session-Id":          {piSession},
		"X-Client-Request-Id": {piSession},
	}
	piBody := []byte(`{"model":"gpt-5","prompt_cache_key":"` + piSession + `"}`)
	outBody, mapping, err := sessionmap.RewriteRequest(ctx, s, credA, "responses", piHeaders, piBody, sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gs := piHeaders.Get("Session-Id")
	if gs == "" || gs == piSession {
		t.Fatalf("expected mapped Session-Id, got %q", gs)
	}
	if piHeaders.Get("X-Client-Request-Id") != gs {
		t.Fatalf("expected X-Client-Request-Id=%q to match Session-Id=%q", piHeaders.Get("X-Client-Request-Id"), gs)
	}
	var parsed map[string]any
	if err := json.Unmarshal(outBody, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["prompt_cache_key"] != gs {
		t.Fatalf("expected prompt_cache_key=%q to match Session-Id=%q", parsed["prompt_cache_key"], gs)
	}
	if mapping.Session(piSession) != gs {
		t.Fatalf("mapping.Session mismatch")
	}

	// OpenCode subagent: parent AAA, child BBB, cache key AAA -> preserve parent/child separation.
	ocHeaders := http.Header{
		"X-Opencode-Session-Id":        {"child-BBB"},
		"X-Opencode-Parent-Session-Id": {"parent-AAA"},
		"X-Session-Id":                 {"parent-AAA"},
		"X-Session-Affinity":           {"parent-AAA"},
	}
	ocBody := []byte(`{"model":"gpt-5","prompt_cache_key":"parent-AAA"}`)
	ocOut, _, err := sessionmap.RewriteRequest(ctx, s, credA, "responses", ocHeaders, ocBody, sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gParent := ocHeaders.Get("X-Opencode-Parent-Session-Id")
	gChild := ocHeaders.Get("X-Opencode-Session-Id")
	if gParent == gChild || gParent == "parent-AAA" || gChild == "child-BBB" {
		t.Fatalf("expected distinct mapped parent/child IDs, got parent=%q child=%q", gParent, gChild)
	}
	if ocHeaders.Get("X-Session-Id") != gParent || ocHeaders.Get("X-Session-Affinity") != gParent {
		t.Fatalf("expected affinity headers to match mapped parent %q", gParent)
	}
	var ocParsed map[string]any
	_ = json.Unmarshal(ocOut, &ocParsed)
	if ocParsed["prompt_cache_key"] != gParent {
		t.Fatalf("expected OpenCode prompt_cache_key=%q, got %v", gParent, ocParsed["prompt_cache_key"])
	}
}

func TestRewriteCodexHierarchyHistoryAndRestore(t *testing.T) {
	t.Parallel()
	db, _, credA, _ := openTestDB(t)
	s := sessionmap.NewStore(db)
	ctx := t.Context()

	// Turn 1 root session: session_id == thread_id == "AAA", turn_id == root_turn_id == "R1", window_id == "AAA:0".
	turnMeta1 := `{"session_id":"AAA","thread_id":"AAA","turn_id":"R1","root_turn_id":"R1","window_id":"AAA:0","window_number":0,"context_window_id":"C1"}`
	h1 := http.Header{
		"Session-Id":            {"AAA"},
		"Thread-Id":             {"AAA"},
		"X-Client-Request-Id":   {"AAA"},
		"X-Codex-Window-Id":     {"AAA:0"},
		"X-Codex-Turn-Metadata": {turnMeta1},
		"X-Codex-Turn-State":    {"keep-turn-state"},
	}
	b1, _ := json.Marshal(map[string]any{
		"model":                "gpt-5",
		"previous_response_id": "resp_keep_1",
		"prompt_cache_key":     "AAA",
		"client_metadata": map[string]any{
			"session_id":            "AAA",
			"thread_id":             "AAA",
			"turn_id":               "R1",
			"x-codex-window-id":     "AAA:0",
			"x-codex-turn-metadata": turnMeta1,
		},
		"input": []any{
			map[string]any{
				"role":    "user",
				"call_id": "call_keep_1",
				"internal_chat_message_metadata_passthrough": map[string]any{
					"turn_id":     "R1",
					"create_time": 1800000000.123,
				},
			},
		},
	})

	out1, m1, err := sessionmap.RewriteRequest(ctx, s, credA, "responses", h1, b1, sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gAAA := h1.Get("Session-Id")
	if h1.Get("Thread-Id") != gAAA || h1.Get("X-Client-Request-Id") != gAAA {
		t.Fatalf("expected session/thread/client-request equality, got %q / %q / %q", gAAA, h1.Get("Thread-Id"), h1.Get("X-Client-Request-Id"))
	}
	if h1.Get("X-Codex-Window-Id") != gAAA+":0" {
		t.Fatalf("expected window_id %q, got %q", gAAA+":0", h1.Get("X-Codex-Window-Id"))
	}
	if h1.Get("X-Codex-Turn-State") != "keep-turn-state" {
		t.Fatalf("x-codex-turn-state should be preserved")
	}

	var p1 map[string]any
	_ = json.Unmarshal(out1, &p1)
	if p1["previous_response_id"] != "resp_keep_1" {
		t.Fatalf("previous_response_id should be preserved")
	}
	cm1 := p1["client_metadata"].(map[string]any)
	gR1 := cm1["turn_id"].(string)
	if gR1 == "" || gR1 == "R1" {
		t.Fatalf("expected mapped turn_id, got %q", gR1)
	}
	var tm1 map[string]any
	_ = json.Unmarshal([]byte(cm1["x-codex-turn-metadata"].(string)), &tm1)
	if tm1["session_id"] != gAAA || tm1["thread_id"] != gAAA || tm1["turn_id"] != gR1 || tm1["root_turn_id"] != gR1 || tm1["window_id"] != gAAA+":0" {
		t.Fatalf("unexpected mapped turn metadata: %#v", tm1)
	}
	if tm1["window_number"] != float64(0) {
		t.Fatalf("window_number should remain 0, got %#v", tm1["window_number"])
	}
	gC1 := tm1["context_window_id"].(string)
	if gC1 == "" || gC1 == "C1" {
		t.Fatalf("expected mapped context_window_id, got %q", gC1)
	}

	// Subagent turn 2 + history (R1 and R2) + guardian cache key + compaction window :1.
	turnMeta2 := `{"session_id":"AAA","thread_id":"SUB1","parent_thread_id":"AAA","forked_from_thread_id":"AAA","turn_id":"R2","parent_turn_id":"R1","root_turn_id":"R1","window_id":"SUB1:1","window_number":1,"context_window_id":"C2"}`
	h2 := http.Header{
		"Session-Id":            {"AAA"},
		"Thread-Id":             {"SUB1"},
		"X-Codex-Window-Id":     {"SUB1:1"},
		"X-Codex-Turn-Metadata": {turnMeta2},
	}
	b2, _ := json.Marshal(map[string]any{
		"model":            "gpt-5",
		"prompt_cache_key": "guardian:AAA",
		"client_metadata": map[string]any{
			"session_id":            "AAA",
			"thread_id":             "SUB1",
			"turn_id":               "R2",
			"x-codex-turn-metadata": turnMeta2,
		},
		"input": []any{
			map[string]any{"role": "user", "internal_chat_message_metadata_passthrough": map[string]any{"turn_id": "R1"}},
			map[string]any{"role": "assistant", "internal_chat_message_metadata_passthrough": map[string]any{"turn_id": "R1"}},
			map[string]any{"role": "user", "internal_chat_message_metadata_passthrough": map[string]any{"turn_id": "R2"}},
		},
	})
	out2, m2, err := sessionmap.RewriteRequest(ctx, s, credA, "responses", h2, b2, sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gSub1 := h2.Get("Thread-Id")
	if gSub1 == gAAA || h2.Get("Session-Id") != gAAA || h2.Get("X-Codex-Window-Id") != gSub1+":1" {
		t.Fatalf("unexpected subagent headers: session=%q thread=%q window=%q", h2.Get("Session-Id"), gSub1, h2.Get("X-Codex-Window-Id"))
	}
	var p2 map[string]any
	_ = json.Unmarshal(out2, &p2)
	if p2["prompt_cache_key"] != "guardian:"+gAAA {
		t.Fatalf("expected guardian:%s, got %v", gAAA, p2["prompt_cache_key"])
	}
	cm2 := p2["client_metadata"].(map[string]any)
	gR2 := cm2["turn_id"].(string)
	var tm2 map[string]any
	_ = json.Unmarshal([]byte(cm2["x-codex-turn-metadata"].(string)), &tm2)
	if tm2["parent_thread_id"] != gAAA || tm2["forked_from_thread_id"] != gAAA || tm2["parent_turn_id"] != gR1 || tm2["root_turn_id"] != gR1 {
		t.Fatalf("expected parent/root references to reuse parent mappings: %#v", tm2)
	}
	if tm2["context_window_id"] == gC1 || tm2["context_window_id"] == "C2" {
		t.Fatalf("expected new context_window_id, got %v", tm2["context_window_id"])
	}
	input2 := p2["input"].([]any)
	inTurn := func(i int) string {
		return input2[i].(map[string]any)["internal_chat_message_metadata_passthrough"].(map[string]any)["turn_id"].(string)
	}
	if inTurn(0) != gR1 || inTurn(1) != gR1 || inTurn(2) != gR2 {
		t.Fatalf("expected per-turn history mapping (%q, %q, %q), got (%q, %q, %q)", gR1, gR1, gR2, inTurn(0), inTurn(1), inTurn(2))
	}

	// Response reverse restoration: output_item.done + unknown ID untouched + DB fallback.
	respEvent := []byte(`{"type":"response.output_item.done","item":{"type":"message","role":"assistant","internal_chat_message_metadata_passthrough":{"turn_id":"` + gR1 + `","create_time":1800000001.456}}}`)
	restored := m1.RestoreResponseJSON(ctx, respEvent)
	if !strings.Contains(string(restored), `"turn_id":"R1"`) || !strings.Contains(string(restored), `1800000001.456`) {
		t.Fatalf("expected turn_id restored to R1 with create_time preserved, got %s", restored)
	}

	// Unknown ID should remain untouched.
	unknownEvent := []byte(`{"type":"response.output_item.done","item":{"internal_chat_message_metadata_passthrough":{"turn_id":"unknown-turn-999"}}}`)
	unchanged := m2.RestoreResponseJSON(ctx, unknownEvent)
	if string(unchanged) != string(unknownEvent) {
		t.Fatalf("expected unknown turn_id untouched, got %s", unchanged)
	}

	// Fast path without passthrough returns exact slice.
	delta := []byte(`{"type":"response.output_text.delta","delta":"hello"}`)
	if string(m1.RestoreResponseJSON(ctx, delta)) != string(delta) {
		t.Fatalf("unexpected change on delta event")
	}
}

func TestRewriteWebSearchAndFailClosed(t *testing.T) {
	t.Parallel()
	db, _, credA, _ := openTestDB(t)
	s := sessionmap.NewStore(db)
	ctx := t.Context()

	wsBody := []byte(`{"id":"AAA","input":[{"role":"user","internal_chat_message_metadata_passthrough":{"turn_id":"R1"}}]}`)
	out, _, err := sessionmap.RewriteRequest(ctx, s, credA, "web_search", http.Header{}, wsBody, sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	_ = json.Unmarshal(out, &parsed)
	if parsed["id"] == "AAA" || parsed["id"] == "" {
		t.Fatalf("expected web_search id mapped, got %v", parsed["id"])
	}

	// Fail closed when DB is closed.
	_ = db.Close()
	_, _, err = sessionmap.RewriteRequest(ctx, s, credA, "responses", http.Header{"Session-Id": {"NEW-ID"}}, []byte(`{"model":"gpt-5"}`), sessionmap.RequestOptions{})
	if !errors.Is(err, sessionmap.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable when DB closed, got %v", err)
	}
}

func TestRewriteDuplicateTurnMetadataAndStandaloneClientRequestID(t *testing.T) {
	t.Parallel()
	db, _, credA, _ := openTestDB(t)
	s := sessionmap.NewStore(db)
	ctx := t.Context()

	// Duplicate X-Codex-Turn-Metadata headers must all be rewritten without leaking raw IDs.
	rawTurn := `{"session_id":"sess-dup","thread_id":"sess-dup","turn_id":"turn-dup"}`
	h := http.Header{
		"X-Codex-Turn-Metadata": {rawTurn, rawTurn},
	}
	_, m, err := sessionmap.RewriteRequest(ctx, s, credA, "responses", h, []byte(`{"model":"gpt-5"}`), sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if m.MappedCacheKey() {
		t.Fatal("MappedCacheKey should be false when prompt_cache_key is absent")
	}
	vals := h.Values("X-Codex-Turn-Metadata")
	if len(vals) != 2 {
		t.Fatalf("expected 2 turn metadata headers, got %d", len(vals))
	}
	for i, v := range vals {
		if strings.Contains(v, "sess-dup") || strings.Contains(v, "turn-dup") {
			t.Fatalf("header[%d] leaked raw identity: %s", i, v)
		}
	}
	if vals[0] != vals[1] {
		t.Fatalf("duplicate turn metadata headers diverged: %s vs %s", vals[0], vals[1])
	}

	// Standalone X-Client-Request-Id without any session must not persist a mapping row.
	reqOnlyHeaders := http.Header{"X-Client-Request-Id": {"req-ephemeral-1"}}
	_, _, err = sessionmap.RewriteRequest(ctx, s, credA, "responses", reqOnlyHeaders, []byte(`{"model":"gpt-5"}`), sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if reqOnlyHeaders.Get("X-Client-Request-Id") != "req-ephemeral-1" {
		t.Fatalf("standalone X-Client-Request-Id should remain unchanged, got %q", reqOnlyHeaders.Get("X-Client-Request-Id"))
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM credential_identity_mappings WHERE client_identity='req-ephemeral-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected 0 DB rows for standalone X-Client-Request-Id, got %d", count)
	}

	// prompt_cache_key without Session-Id must set MappedCacheKey=true.
	cacheOnlyBody := []byte(`{"model":"gpt-5","prompt_cache_key":"cache-only-1"}`)
	outCache, cacheMap, err := sessionmap.RewriteRequest(ctx, s, credA, "responses", http.Header{}, cacheOnlyBody, sessionmap.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !cacheMap.MappedCacheKey() {
		t.Fatal("MappedCacheKey should be true when prompt_cache_key is mapped")
	}
	if strings.Contains(string(outCache), "cache-only-1") {
		t.Fatalf("prompt_cache_key was not rewritten: %s", outCache)
	}
}

func TestRewriteWSRepeatedRequestIDs(t *testing.T) {
	t.Parallel()
	db, _, id, _ := openTestDB(t)
	s := sessionmap.NewStore(db)
	const name = "X-Client-Request-Id"
	h := http.Header{name: {"S", "opaque", "other", "S"}}
	resume := h.Clone()
	_, first, err := sessionmap.RewriteRequest(t.Context(), s, id, "responses-ws", h,
		[]byte(`{"client_metadata":{"session_id":"S","thread_id":"other"}}`), sessionmap.RequestOptions{SessionID: "S"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{first.Session("S"), "opaque", first.Session("other"), first.Session("S")}
	_, next, err := sessionmap.RewriteRequest(t.Context(), s, id, "responses-ws", resume,
		[]byte(`{"previous_response_id":"r","prompt_cache_key":"opaque"}`), sessionmap.RequestOptions{Resume: &first.Handshake})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.Values(name), want) || !slices.Equal(resume.Values(name), want) || next.Handshake != first.Handshake {
		t.Fatalf("handshake changed: first=%v next=%v want=%v", h.Values(name), resume.Values(name), want)
	}
}
