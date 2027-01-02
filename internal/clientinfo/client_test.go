package clientinfo

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestClientSamples(t *testing.T) {
	if !slices.Equal(Kinds(), []Kind{"codex", "claude_code", "opencode", "pi", "grok_build", "zcode", "omp", "dsh", "other"}) {
		t.Fatal(Kinds())
	}
	for _, tc := range []struct {
		kind       Kind
		op         string
		headers    http.Header
		id, source string
	}{
		{Codex, "responses", http.Header{"User-Agent": {"codex_cli_rs/0.1"}, "Session-Id": {"Root"}}, "Root", "session-id"},
		{ClaudeCode, "chat_completion", http.Header{"User-Agent": {"claude-cli/2.1.358"}, "x-claude-code-session-id": {"cc"}}, "cc", "x-claude-code-session-id"},
		{OpenCode, "responses", http.Header{"User-Agent": {"opencode/latest/2.6.7/cli"}, "X-OpenCode-Session-Id": {"ses_fork"}, "X-Session-ID": {"ses_parent"}}, "ses_fork", "x-opencode-session-id"},
		{Pi, "responses", http.Header{"User-Agent": {"pi/1.12.0"}, "Session-Id": {"pi-1"}}, "pi-1", "session-id"},
		{Pi, "chat_completion", http.Header{"User-Agent": {"pi/1.10.0"}, "session_id": {"pi-2"}, "X-Session-Affinity": {"pi-2"}}, "pi-2", "session_id"},
		{GrokBuild, "responses", http.Header{"User-Agent": {"grok-shell/1.0.116"}, "x-grok-session-id": {"task"}, "x-grok-conv-id": {"turn-summary-one"}}, "task", "x-grok-session-id"},
		{ZCode, "chat_completion", http.Header{"User-Agent": {"ZCode/4.2.0"}, "x-session-id": {"zcode-abc"}, "x-opencode-session": {"cache"}}, "zcode-abc", "x-session-id"},
		{OMP, "chat_completion", http.Header{"User-Agent": {"omp/19.8.15"}, "X-Session-Id": {"omp-one"}}, "omp-one", "x-session-id"},
		{DSH, "responses", http.Header{"User-Agent": {"deepseek-harness/0.4.0-rc.1 dsh-profile/default pi/1.11.0"}, "Session-Id": {"dsh"}}, "dsh", "session-id"},
		{Other, "responses-ws", http.Header{"Session-Id": {"omp-one"}}, "omp-one", "session-id"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			want := Info{Client: Client{Kind: tc.kind}, SessionID: tc.id, Source: tc.source}
			if got := FromHeader(tc.headers, tc.op); got != want || Identify(tc.headers) != want.Client {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestApplicationSignals(t *testing.T) {
	for _, tc := range []struct {
		h    http.Header
		want Kind
	}{
		{nil, Other},
		{http.Header{"User-Agent": {`sdk/1 (nested (codex-tui/1) \) pi/1) myomp/1 not-opencode/2`}, "Anthropic-Version": {"v1"}, "X-OpenCode-Client": {"cli"}}, Other},
		{http.Header{"UsEr-AgEnT": {"SDK/1 CoDeX_VsCode/2"}}, Codex},
		{http.Header{"Originator": {"codex-tui"}}, Codex},
		{http.Header{"User-Agent": {"Codex Desktop/1"}}, Codex},
		{http.Header{"Originator": {"codex-custom"}, "User-Agent": {"my Codex client"}}, Other},
		{http.Header{"User-Agent": {"pi/1"}, "X-DeepSeek-Harness-Session-Id": {"d"}}, DSH},
		{http.Header{"User-Agent": {"pi/1"}, "X-Claude-Code-Session-ID": {"c"}}, ClaudeCode},
		{http.Header{"x-opencode-session-id": {"oc"}}, OpenCode},
		{http.Header{"X-Grok-Client-Identifier": {"grok-shell"}}, GrokBuild},
		{http.Header{"X-ZCode-App-Version": {"4.2"}, "X-Title": {"Z Code@electron"}}, ZCode},
		{http.Header{"X-Title": {"Z Code@cli"}}, Other},
		{http.Header{"x-gateway-client": {"omp"}}, OMP},
		{http.Header{"X-Gateway-Client": {"unknown"}}, Other},
		{http.Header{"User-Agent": {"omp/1", "OMP/2"}, "X-Gateway-Client": {"omp"}}, OMP},
	} {
		if got := Identify(tc.h); got != (Client{Kind: tc.want}) {
			t.Errorf("%v: got %+v, want %s", tc.h, got, tc.want)
		}
	}
	for _, h := range []http.Header{
		{"User-Agent": {"omp/1 opencode/2"}},
		{"User-Agent": {"grok-shell/1", "claude-cli/2"}},
		{"User-Agent": {"codex-tui/1"}, "X-Gateway-Client": {"other"}},
		{"X-Gateway-Client": {"omp", "pi"}},
		{"x-opencode-session-id": {"a"}, "x-claude-code-session-id": {"b"}},
	} {
		if got := Identify(h); got != (Client{Conflict: true}) {
			t.Errorf("%v: conflict classified as %+v", h, got)
		}
	}
}

func TestPiOpenRouterSession(t *testing.T) {
	for op, keys := range map[string][]string{
		"responses":       {"Session-Id"},
		"chat_completion": {"session_id", "X-Session-Affinity"},
	} {
		h := http.Header{"User-Agent": {"pi/1.12.0"}, "X-Session-Id": {"pi-router"}}
		want := Info{Client: Client{Kind: Pi}, SessionID: "pi-router", Source: "x-session-id"}
		if got := FromHeader(h, op); got != want {
			t.Errorf("%s: %+v", op, got)
		}
		for _, key := range keys {
			h.Set(key, "pi-router")
			if got := FromHeader(h, op); got.Invalid || got.SessionID != want.SessionID {
				t.Errorf("%s rejected matching %s: %+v", op, key, got)
			}
			h.Set(key, "different")
			if got := FromHeader(h, op); !got.Invalid {
				t.Errorf("%s accepted conflicting %s: %+v", op, key, got)
			}
			h.Del(key)
		}
		h.Set("X-Gateway-Client", "pi,opencode")
		if got := FromHeader(h, op); !got.Conflict || got.Source != "" {
			t.Errorf("%s treated a possible OpenCode parent as a session: %+v", op, got)
		}
	}
	for _, op := range []string{"responses-ws", "anthropic_messages", "gemini_generate_content"} {
		h := http.Header{"User-Agent": {"pi/1.12.0"}, "X-Session-Id": {"pi-router"}}
		if got := FromHeader(h, op); got.Source != "" {
			t.Errorf("%s inferred a session: %+v", op, got)
		}
	}
}

func TestIgnoreHopByHop(t *testing.T) {
	h := http.Header{"cOnNeCtIoN": {"keep-alive, USER-agent", "session-id, X-Gateway-Client, x-opencode-session-id"}, "User-Agent": {"pi/1"}, "Session-ID": {"bad,value"}, "x-gateway-client": {"codex"}, "X-OpenCode-Session-Id": {"oc"}}
	if got := FromHeader(h, "responses"); got != (Info{Client: Client{Kind: Other}}) {
		t.Fatal(got)
	}
}

func TestConflictingClientsSession(t *testing.T) {
	for _, tc := range []struct {
		h          http.Header
		id, source string
	}{
		{http.Header{"User-Agent": {"omp/19.8.15"}, "X-Gateway-Client": {"codex"}, "Session-Id": {"root"}}, "root", "session-id"},
		{http.Header{"User-Agent": {"zcode/4 omp/19"}, "X-Session-Id": {"root"}}, "root", "x-session-id"},
		{http.Header{"User-Agent": {"omp/19 opencode/2"}, "X-Session-Id": {"parent"}}, "", ""},
		{http.Header{"User-Agent": {"omp/19"}, "X-OpenCode-Session-Id": {"fork"}, "X-Session-Id": {"parent"}}, "fork", "x-opencode-session-id"},
	} {
		got := FromHeader(tc.h, "responses")
		if got.Client != (Client{Conflict: true}) || got.Invalid || got.SessionID != tc.id || got.Source != tc.source {
			t.Errorf("%v: %+v", tc.h, got)
		}
	}
	h := http.Header{"User-Agent": {"omp/19"}, "X-Gateway-Client": {"codex"}, "Session-Id": {"cache,override"}}
	got := FromHeader(h, "responses-ws").WithMetadata([]byte(`{"session_id":"root"}`))
	if got.Client != (Client{Conflict: true}) || got.Invalid || got.SessionID != "root" || got.Source != "client_metadata.session_id" {
		t.Fatal(got)
	}
}

func TestNoSessionInference(t *testing.T) {
	for _, h := range []http.Header{
		{"User-Agent": {"opencode/2"}, "X-OpenCode-Session": {"cache"}, "X-Session-Affinity": {"cache"}, "X-Session-ID": {"cache"}},
		{"User-Agent": {"pi/1"}},
		{"User-Agent": {"pi/1"}, "X-Session-Affinity": {"cache"}},
		{"User-Agent": {"grok-shell/1"}, "X-Grok-Session-Id": {"  "}, "X-Grok-Conv-Id": {"turn-summary-abc"}},
		{"User-Agent": {"codex-tui/1"}, "Thread-Id": {"thread"}, "X-Client-Request-Id": {"request"}, "X-Codex-Window-Id": {"window"}},
		{"session_id": {"library"}},
	} {
		if got := FromHeader(h, "chat_completion"); got.SessionID != "" || got.Invalid || got.Source != "" {
			t.Errorf("%v: %+v", h, got)
		}
	}
}

func TestNormalizeSession(t *testing.T) {
	const id = "ABCDEF12-3456-7890-ABCD-1234567890AB"
	h := http.Header{"SESSION-ID": {"  " + id + "  ", ""}, "Session-Id": {strings.ToLower(id)}, "X-Session-ID": {id}}
	if got := FromHeader(h, "responses"); got.SessionID != strings.ToLower(id) || got.Invalid {
		t.Fatal(got)
	}
	opaque := strings.Repeat("Ab", 256)
	if got := FromHeader(http.Header{"Session-Id": {opaque}}, "responses"); got.SessionID != opaque || got.Invalid {
		t.Fatal(got)
	}
	for _, h := range []http.Header{
		{"Session-Id": {"a", "A"}}, {"Session-Id": {"a"}, "X-Session-Id": {"b"}},
		{"Session-Id": {opaque + "x"}}, {"Session-Id": {"a,b"}}, {"Session-Id": {"a b"}},
		{"Session-Id": {"a\tb"}}, {"Session-Id": {"ñ"}}, {"Session-Id": {"\x7f"}},
		{"x-opencode-session-id": {"x", "y"}},
	} {
		if got := FromHeader(h, "responses"); !got.Invalid {
			t.Errorf("accepted %v", h)
		}
	}
}

func TestCodexSessionPrecedence(t *testing.T) {
	h := http.Header{"Originator": {"codex_cli_rs"}, "Session-Id": {"cache"}, "X-Codex-Turn-Metadata": {`{"session_id":"TurnRoot"}`}}
	base := FromHeader(h, "responses-ws")
	if base.SessionID != "TurnRoot" || base.Source != "x-codex-turn-metadata" {
		t.Fatal(base)
	}
	got := base.WithMetadata([]byte(`{"session_id":" BodyRoot ","thread_id":"sub"}`))
	if got.SessionID != "BodyRoot" || got.Source != "client_metadata.session_id" || got.Invalid {
		t.Fatal(got)
	}
	if got := base.WithMetadata([]byte(`{"session_id":"  "}`)); got != base {
		t.Fatal(got)
	}
	for _, raw := range []string{`{"session_id":"X","session_id":"Y"}`, `{"session_id":1}`, `{"session_id":"bad\n"}`} {
		if got := base.WithMetadata([]byte(raw)); !got.Invalid {
			t.Errorf("accepted %s", raw)
		}
	}
	other := FromHeader(nil, "responses").WithMetadata([]byte(`{"session_id":"not-codex"}`))
	if other.SessionID != "" || other.Kind != Other {
		t.Fatal(other)
	}
}

func TestCodexNestedTurnMetadata(t *testing.T) {
	h := http.Header{"User-Agent": {"codex_cli_rs/1"}, "Session-Id": {"cache"}}
	nested := []byte(`{"x-codex-turn-metadata":"{\"session_id\":\"root\"}"}`)
	got := FromHeader(h, "responses-ws").WithMetadata(nested)
	if got.SessionID != "root" || got.Source != "x-codex-turn-metadata" || got.Invalid {
		t.Error(got)
	}
	h.Set("X-Codex-Turn-Metadata", `{"session_id":"different"}`)
	base := FromHeader(h, "responses")
	if got := base.WithMetadata(nested); !got.Invalid {
		t.Errorf("conflicting turn metadata: %+v", got)
	}
	got = base.WithMetadata([]byte(`{"x-codex-turn-metadata":"{\"session_id\":\"root\"}","session_id":"direct"}`))
	if got.SessionID != "direct" || got.Invalid {
		t.Error(got)
	}
}

func TestCodexWireHeaderIdentification(t *testing.T) {
	// pi-codex standalone web_search: no Codex UA, only originator=pi + x-codex-turn-metadata.
	h := http.Header{
		"Originator":            {"pi"},
		"X-Codex-Turn-Metadata": {`{"session_id":"019d0000-0000-7000-8000-000000000001","thread_id":"t1","turn_id":"r1"}`},
	}
	got := FromHeader(h, "web_search")
	if got.Client != (Client{Kind: Codex}) || got.SessionID != "019d0000-0000-7000-8000-000000000001" || got.Source != "x-codex-turn-metadata" || got.Invalid {
		t.Fatalf("web_search codex wire header: got %+v", got)
	}
	// pi-codex responses with pi (...) UA + x-codex-window-id + client_metadata.
	hResp := http.Header{
		"User-Agent":        {"pi (linux 6.12.0; x64)"},
		"Originator":        {"pi"},
		"X-Codex-Window-Id": {"thread-1:0"},
		"Session-Id":        {"cache-id"},
	}
	gotResp := FromHeader(hResp, "responses").WithMetadata([]byte(`{"session_id":"019d0000-0000-7000-8000-000000000002"}`))
	if gotResp.Client != (Client{Kind: Codex}) || gotResp.SessionID != "019d0000-0000-7000-8000-000000000002" || gotResp.Source != "client_metadata.session_id" || gotResp.Invalid {
		t.Fatalf("responses codex wire header: got %+v", gotResp)
	}
	// Codex wire headers override weak pi/version UA without conflict.
	hPiVer := http.Header{
		"User-Agent":            {"pi/1.12.0"},
		"X-Codex-Turn-Metadata": {`{"session_id":"root-pi"}`},
	}
	if got := FromHeader(hPiVer, "web_search"); got.Client != (Client{Kind: Codex}) || got.SessionID != "root-pi" || got.Invalid {
		t.Fatalf("pi/ver + codex turn metadata: got %+v", got)
	}
	// Strong clients (e.g. omp) do not conflict with Codex wire headers.
	hOmp := http.Header{
		"User-Agent":            {"omp/19.8.15"},
		"X-Codex-Turn-Metadata": {`{"session_id":"root-omp"}`},
		"Session-Id":            {"omp-ses"},
	}
	if got := FromHeader(hOmp, "responses"); got.Client != (Client{Kind: OMP}) || got.SessionID != "omp-ses" || got.Invalid {
		t.Fatalf("omp + codex turn metadata: got %+v", got)
	}
	// Blank Codex wire header does not identify as Codex.
	if got := Identify(http.Header{"X-Codex-Turn-Metadata": {"   "}}); got != (Client{Kind: Other}) {
		t.Fatalf("blank codex wire header: got %+v", got)
	}
	// Hop-by-hop Connection header strips Codex wire headers.
	if got := Identify(http.Header{"Connection": {"x-codex-turn-metadata"}, "X-Codex-Turn-Metadata": {`{"session_id":"root"}`}}); got != (Client{Kind: Other}) {
		t.Fatalf("hop-by-hop stripped codex wire header: got %+v", got)
	}
}
