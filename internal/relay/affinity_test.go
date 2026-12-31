package relay

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oai404iao/ai_gateway/internal/affinity"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func TestAffinityRefreshAndExpiry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var b bindings
		snap := new(routing.Snapshot)
		p, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":2,"default_ttl_seconds":5,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"request_header","name":"session_id"}]}]}`))
		if err != nil {
			t.Fatal(err)
		}
		snap.Settings.Affinity = p
		b.reconcile(snap)
		match := func(session string) *binding {
			h := http.Header{}
			h.Set("session_id", session)
			return b.match(snap, &routing.Key{ID: "k"}, &routing.Route{Rule: "r", Operation: "responses"}, h, nil, [32]byte{})
		}
		candidate := &routing.Candidate{ID: "x", Model: "m"}
		b.remember(match("a"), candidate, false)
		stale := match("a")
		b.remember(match("b"), candidate, false)
		time.Sleep(time.Second)
		b.remember(match("a"), candidate, false)
		b.forget(stale)
		b.remember(match("c"), candidate, false)
		if match("a").hit == nil || match("b").hit != nil || match("c").hit == nil {
			t.Fatal("refresh was removed by a stale failure or capacity eviction")
		}
		time.Sleep(5 * time.Second)
		if match("a").hit != nil {
			t.Fatal("expired session")
		}
		hit := match("c")
		b.reconcile(new(routing.Snapshot))
		b.remember(hit, candidate, false)
		b.reconcile(snap)
		if match("c").hit != nil {
			t.Fatal("retired policy repopulated")
		}
	})
}

func TestSessionStrictCacheIsolation(t *testing.T) {
	t.Parallel()
	var b bindings
	snap := new(routing.Snapshot)
	p, err := affinity.Parse([]byte(`{"enabled":true,"max_entries":10,"default_ttl_seconds":60,"rules":[{"name":"sticky","enabled":true,"api_formats":["open_ai_responses"],"model_regex":[],"key_sources":[{"type":"json_pointer","pointer":"/prompt_cache_key"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	snap.Settings.Affinity = p
	b.reconcile(snap)
	key := &routing.Key{ID: "key", Groups: []string{"group"}}
	a := &routing.Candidate{ID: "a", Channel: "A", Group: "group", Provider: "general", Weight: 1}
	other := *a
	other.ID, other.Channel = "b", "B"
	r := &routing.Route{Operation: "responses-ws", Rule: "rule", Model: "m", Candidates: []*routing.Candidate{a, &other}}
	match := func(id byte) *binding {
		return b.match(snap, key, r, nil, []byte(`{"prompt_cache_key":"shared"}`), [32]byte{id})
	}
	b.remember(match(1), a, true)
	root, fork := match(1), match(2)
	if root.hit == nil || fork.hit != nil || match(0).hit != nil || fork.digest != root.digest {
		t.Fatal("cache isolation changed the provider seed or leaked a strict hit")
	}
	s := Service{State: routing.NewState()}
	req := &request{key: key, route: r, session: root, real: sessionKey{key.ID, [32]byte{1}}, bound: channelBinding{channel: "B", locked: true}}
	req.in.Model = "m"
	if c, e := s.selectCandidate(req, r.Operation, ws.Route{}); c != nil || e == nil || e.Code != "session_channel_unavailable" {
		t.Fatal(c, e)
	}
	req.in.Previous = "old"
	req.bound.locked = false
	resume := ws.Route{ID: other.ID, Provider: other.Provider, ClientModel: "m", SessionDigest: req.real.digest}
	if c, e := s.selectCandidate(req, r.Operation, resume); c != nil || e == nil || e.Code != "previous_response_not_found" {
		t.Fatal(c, e)
	}
	req.session = fork
	req.real.digest = [32]byte{2}
	resume.SessionDigest = req.real.digest
	req.bound.channel = "A"
	c, e := s.selectCandidate(req, r.Operation, resume)
	if e != nil || c == nil || c.Channel != "B" {
		t.Fatal(c, e)
	}
	c.Release()
}

func TestParentSelectsOnlyPermittedNativeTarget(t *testing.T) {
	s := Service{State: routing.NewState()}
	chat := &routing.Candidate{ID: "chat", Channel: "A", Group: "allowed", Provider: "general", TargetOperation: "chat_completion", Weight: 1}
	native := &routing.Candidate{ID: "native", Channel: "A", Group: "allowed", Provider: "general", TargetOperation: "responses", Priority: 1, Weight: 1}
	other := *native
	other.ID, other.Channel, other.Priority = "other", "B", 0
	route := &routing.Route{Operation: "responses", Candidates: []*routing.Candidate{chat, &other, native}}
	req := &request{key: &routing.Key{Groups: []string{"allowed"}}, route: route, bound: channelBinding{channel: "A"}}
	req.in.Previous = "r1"
	c, e := s.selectCandidate(req, route.Operation, ws.Route{})
	if e != nil || c == nil || c.Candidate != native {
		t.Fatal(c, e)
	}
	c.Release()
	native.Group = "denied"
	if c, e = s.selectCandidate(req, route.Operation, ws.Route{}); c != nil || e == nil || e.Code != "unsupported_conversion" || e.Param != "/previous_response_id" {
		t.Fatal(c, e)
	}
}
