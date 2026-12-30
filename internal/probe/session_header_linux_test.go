package probe

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestSessionHeaderProbe(t *testing.T) {
	ctx := t.Context()
	type probeWire struct {
		headers http.Header
		body    string
	}
	seen := make(chan probeWire, 4)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		seen <- probeWire{r.Header, string(body)}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"wire","usage":{"input_tokens":2,"output_tokens":3}}`)
	}))
	defer up.Close()
	db := testutil.SQLite(t)
	seedRoute(t, db, true)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.Exec(query, args...)
		must(t, err)
	}
	socket := os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET")
	wire := map[bool]string{false: "go", true: "rust"}[socket != ""]
	exec(`INSERT INTO users(id,display_name,role) VALUES($1,'owner','admin')`, id)
	exec(`UPDATE upstream_accesses SET base_url=$1,updated_at=ag_now()`, up.URL)
	exec(`UPDATE upstream_channels SET credential_id=NULL,upstream_session_header='CommandCodeSessionId',updated_at=ag_now();
 UPDATE models SET advanced_billing='{"request_multipliers":[{"json_pointer":"/metadata/plan","value":"gold","multiplier":2}]}',updated_at=ag_now();
 UPDATE config_templates SET document='{"version":2,"api_format":"open_ai_responses","request_headers":{"set":{"User-Agent":"probe-agent"}},"request_json":[{"op":"add","path":"/metadata","value":{"plan":"gold"}}]}',updated_at=ag_now();
 UPDATE channel_capabilities SET test_model='wire',test_pricing_model_id=id,updated_at=ag_now()`)
	setProbePolicy(t, db, true, "global", nil)
	testutil.SetDefaultTransport(t, db, true, wire)
	rt := new(routing.Runtime)
	must(t, rt.Reload(ctx, db, true))
	w := New(db, true, rt, socket, new(ledger.Pipeline))
	must(t, w.identity(ctx))
	cfg := w.activeSchedule()
	run := func(wantMetadata bool, wantCost, wantUA string) uuid.UUID {
		t.Helper()
		must(t, w.probe(ctx, ctx, id, cfg))
		if len(seen) != 1 {
			t.Fatalf("probe calls=%d", len(seen))
		}
		msg := <-seen
		values := msg.headers.Values("CommandCodeSessionId")
		var cost string
		must(t, db.QueryRow(`SELECT cost_amount FROM request_metering_facts WHERE outcome='succeeded' ORDER BY completed_at DESC LIMIT 1`).Scan(&cost))
		t.Logf("%s probe received Commandcodesessionid count=%d cost=%s body=%s", wire, len(values), cost, msg.body)
		if got := msg.headers.Values("User-Agent"); !slices.Equal(got, []string{wantUA}) {
			t.Fatalf("probe User-Agent = %q, want [%q]", got, wantUA)
		}
		if strings.Contains(msg.body, `"metadata"`) != wantMetadata || cost != wantCost {
			t.Fatal(msg.body, cost)
		}
		if len(values) != 1 {
			t.Fatal("expected one probe header")
		}
		value, err := uuid.Parse(values[0])
		must(t, err)
		return value
	}
	first := run(true, "0.00001", "probe-agent")
	exec(`UPDATE upstream_channels SET filter_client_metadata=TRUE,upstream_user_agent='channel-probe/1',updated_at=ag_now()`)
	must(t, rt.Reload(ctx, db, true))
	next := run(false, "0.000005", "channel-probe/1")
	if first == next || first.Version() != 8 || next.Version() != 8 {
		t.Fatal("probe did not use independent UUIDv8 values")
	}
	stale, err := w.prepare(ctx, id, cfg)
	must(t, err)
	exec(`UPDATE upstream_channels SET upstream_session_header=NULL,updated_at=ag_now()`)
	must(t, w.execute(ctx, ctx, stale))
	exec(`UPDATE upstream_channels SET upstream_session_header='COMMANDCODESESSIONID',updated_at=ag_now();
 UPDATE config_templates SET document='{"version":1,"api_format":"open_ai_responses","request_headers":{"remove":["CommandCodeSessionId"]}}',updated_at=ag_now()`)
	if err := w.probe(ctx, ctx, id, cfg); !errors.Is(err, routing.ErrInvalidConfig) {
		t.Fatalf("conflicting probe transform: %v", err)
	}
	var bindings, sent, notStarted int
	must(t, db.QueryRow(`SELECT (SELECT count(*) FROM session_channel_bindings),count(*) FILTER(WHERE outcome='succeeded'),count(*) FILTER(WHERE upstream_outcome='not_started') FROM request_metering_facts WHERE request_source='scheduled_test'`).Scan(&bindings, &sent, &notStarted))
	t.Logf("probe bindings=%d successful=%d not_started=%d stale/conflict calls=%d", bindings, sent, notStarted, len(seen))
	if len(seen) != 0 || bindings != 0 || sent != 2 || notStarted != 1 {
		t.Fatal("probe created a binding or sent a stale/conflicting header")
	}
}
