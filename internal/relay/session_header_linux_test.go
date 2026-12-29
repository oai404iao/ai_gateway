package relay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

const customSession = "CommandCodeSessionId"

func receivedSession(t *testing.T, h http.Header, name string) string {
	t.Helper()
	values := h.Values(name)
	t.Logf("received %s count=%d", http.CanonicalHeaderKey(name), len(values))
	if len(values) != 1 {
		t.Fatal("expected exactly one session header")
	}
	id, err := uuid.Parse(values[0])
	check(t, err)
	if id.Version() != 8 || id.Variant() != uuid.RFC4122 || id.String() != values[0] {
		t.Fatal("not a canonical UUIDv8")
	}
	return values[0]
}

func (f *sessionFlow) postHeaders(t *testing.T, body string, h http.Header) http.Header {
	t.Helper()
	f.post(t, body, h, 200, "")
	return f.settle(t, "B", .006).header
}

func TestSessionHeaderReal(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	var clock atomic.Int64
	clock.Store(604799)
	f.s.SetSessionClockForTest(&clock)
	publishChange(t, f.s, `UPDATE upstream_channels SET upstream_session_header='sEsSiOn-iD',updated_at=ag_now()`)
	h := http.Header{"Session-Id": {"root", "root"}}
	first := receivedSession(t, f.postHeaders(t, flowMain, h), "Session-Id")
	f.restart(t)
	clock.Store(604800)
	f.s.SetSessionClockForTest(&clock)
	alt := receivedSession(t, f.postHeaders(t, flowAlt, h), "Session-Id")
	chat := receivedSession(t, f.postHeaders(t, flowChat, h), "Session-Id")
	if alt != first || chat != first {
		t.Fatal("real session changed across restart, window, model or operation")
	}
	f.dial(t, http.Header{"Originator": {"codex_cli_rs"}})
	ws := f.completed(t, `{"type":"response.create","model":"client-model","client_metadata":{"session_id":"root"}}`, "B", "", 1)
	continued := f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`, "B", "resp1", 1)
	if receivedSession(t, ws.header, "Session-Id") != first || receivedSession(t, continued.header, "Session-Id") != first {
		t.Fatal("HTTP and WS disagree on the same logical channel")
	}
	f.rejected(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp2","client_metadata":{"session_id":"fork"}}`, 404, "previous_response_not_found")
	second := h.Clone()
	second.Set("Authorization", "Bearer second-local")
	otherKey := receivedSession(t, f.postHeaders(t, flowMain, second), "Session-Id")
	otherID := receivedSession(t, f.postHeaders(t, flowMain, http.Header{"Session-Id": {"fork"}}), "Session-Id")
	if first == otherKey || first == otherID || otherKey == otherID {
		t.Fatal("real session not scoped by Key and ID")
	}
	f.rows(t, "parity:B:false:1", "parity:B:false:5", "second:B:false:1")
}

func TestSessionHeaderWindow(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	var clock atomic.Int64
	clock.Store(1209599)
	f.s.SetSessionClockForTest(&clock)
	publishChange(t, f.s, `UPDATE upstream_channels SET upstream_session_header='CommandCodeSessionId',updated_at=ag_now()`)
	old := receivedSession(t, f.postHeaders(t, flowChat, nil), customSession)
	other := receivedSession(t, f.postHeaders(t, flowMain, http.Header{"Authorization": {"Bearer second-local"}}), customSession)
	if other == old {
		t.Fatal("format value shared across Keys")
	}
	f.restart(t)
	f.s.SetSessionClockForTest(&clock)
	f.dial(t, http.Header{})
	first := f.completed(t, retireCreate, "B", "", 1)
	clock.Store(1209600)
	second := f.completed(t, retireCreate, "B", "", 2)
	next := receivedSession(t, second.header, customSession)
	if receivedSession(t, first.header, customSession) != old || next == old {
		t.Fatal("format window was not shared or independent create used an expired header")
	}
	f.dial(t, http.Header{})
	continued := f.completed(t, `{"type":"response.create","model":"client-model","previous_response_id":"resp1"}`, "B", "resp1", 1)
	if receivedSession(t, continued.header, customSession) != old {
		t.Fatal("exact continuation lost its original window")
	}
	publishChange(t, f.s, `UPDATE upstream_channels SET upstream_session_header='X-Session-Id',updated_at=ag_now()`)
	f.missing(t, "resp3")
	changed := f.completed(t, retireCreate, "B", "", 3)
	if receivedSession(t, changed.header, "X-Session-Id") != next || changed.header.Values(customSession) != nil {
		t.Fatal("header rename changed the scope or retained the old field")
	}
	publishChange(t, f.s, `UPDATE upstream_channels SET upstream_session_header=NULL,updated_at=ag_now()`)
	f.missing(t, "resp4")
	cleared := f.completed(t, retireCreate, "B", "", 4)
	if cleared.header.Values("X-Session-Id") != nil || cleared.header.Values(customSession) != nil || f.s.Load().Affinity != 0 {
		t.Fatal("cleared header or synthetic identity survived")
	}
	f.rows(t)
}

func TestSessionHeaderRuntimeConflict(t *testing.T) {
	t.Parallel()
	f := newSessionFlow(t)
	// Simulate a bad execution target even though configuration admission rejects it.
	for _, op := range []string{"responses", "responses-ws"} {
		c := f.s.Runtime.Current().Routes[[2]string{op, "client-model"}].Candidates[0]
		c.Auth, c.Header, c.UpstreamSessionHeader = "header", "X-Custom-Auth", "x-CUSTOM-auth"
	}
	h := http.Header{"Session-Id": {"blocked"}}
	f.post(t, flowMain, h, 502, "upstream_unavailable")
	f.dial(t, h)
	f.rejected(t, retireCreate, 502, "upstream_unavailable")
	f.rows(t)
}

func TestSessionHeaderRetry(t *testing.T) {
	t.Parallel()
	var clock atomic.Int64
	clock.Store(604799)
	seen := make(chan http.Header, 4)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		if readSessionModel(t, r) == "upstream-alias" {
			clock.Store(604800)
			w.WriteHeader(503)
			io.WriteString(w, sessionRejection)
			return
		}
		io.WriteString(w, sessionSuccess)
	}))
	defer up.Close()
	s := publicationService(t, up.URL)
	defer s.Close()
	s.SetSessionClockForTest(&clock)
	h := s.Handler()
	sessionPaths(t, s)
	publishChange(t, s, `UPDATE upstream_channels SET upstream_session_header='CommandCodeSessionId',updated_at=ag_now()`)
	checkSessionReply(t, inputPost(h, sessionCall("", "codex_cli_rs/1")), 200, "ok")
	if len(seen) != 2 {
		t.Fatalf("retry calls=%d", len(seen))
	}
	primary := receivedSession(t, <-seen, customSession)
	backup := receivedSession(t, <-seen, customSession)
	checkSessionReply(t, inputPost(h, sessionCall("", "pi/1")), 200, "ok")
	rolled := receivedSession(t, <-seen, customSession)
	clock.Store(604799)
	checkSessionReply(t, inputPost(h, sessionCall("", "pi/1")), 200, "ok")
	before := receivedSession(t, <-seen, customSession)
	if primary == backup || backup == rolled || backup != before {
		t.Fatal("retry did not rederive on the backup channel in the frozen window")
	}
	var bindings int
	check(t, s.DB.QueryRow(`SELECT count(*) FROM session_channel_bindings`).Scan(&bindings))
	if bindings != 0 {
		t.Fatal("format values created a binding")
	}
}
