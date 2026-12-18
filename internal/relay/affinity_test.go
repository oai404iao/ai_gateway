package relay

import (
	"github.com/oai404iao/ai_gateway/internal/affinity"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestAffinityRefreshAndExpiry(t *testing.T) {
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
			return b.match(snap, &routing.Key{ID: "k"}, &routing.Route{Rule: "r", Operation: "responses"}, h, nil)
		}
		candidate := routing.Identity{ID: "x", Model: "m"}
		b.remember(match("a"), candidate)
		stale := match("a")
		b.remember(match("b"), candidate)
		time.Sleep(time.Second)
		b.remember(match("a"), candidate)
		b.forget(stale)
		b.remember(match("c"), candidate)
		if match("a").hit == nil || match("b").hit != nil || match("c").hit == nil {
			t.Fatal("refresh was removed by a stale failure or capacity eviction")
		}
		time.Sleep(5 * time.Second)
		if match("a").hit != nil {
			t.Fatal("expired session")
		}
		hit := match("c")
		b.reconcile(new(routing.Snapshot))
		b.remember(hit, candidate)
		b.reconcile(snap)
		if match("c").hit != nil {
			t.Fatal("retired policy repopulated")
		}
	})
}
