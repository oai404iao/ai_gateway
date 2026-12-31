package scripts_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/console"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestScriptPublication(t *testing.T) {
	const collection = "/console/v1/transforms/scripts"
	const preview = "/console/v1/transforms/script-previews"
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	require := func(ok bool, why string) {
		t.Helper()
		if !ok {
			t.Fatal(why)
		}
	}
	db, dsn := testutil.ParityDB(t, "https://example.test", "chat_completion")
	sqlite := strings.HasPrefix(dsn, "sqlite:")
	ctx := t.Context()
	check(auth.BootstrapAdmin(ctx, db, sqlite, "owner@example.test", "Owner", "test login credentials"))
	cfg := config.Config{Auth: testutil.AuthConfig(t)}
	cfg.Limits.Console = 256 << 10
	ui, err := console.Prepare(cfg)
	check(err)
	rt := new(routing.Runtime)
	svc := &relay.Service{DB: db, SQLite: sqlite, Runtime: rt}
	check(svc.Reload(ctx))
	mux := ui.Handler(db, sqlite, svc.Reload, svc)
	token := "local-parity-only"
	call := func(method, path, body, tag string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("If-Match", tag)
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	get := func(path string) *httptest.ResponseRecorder { t.Helper(); return call("GET", path, "", "", 200) }
	field := func(w *httptest.ResponseRecorder, key string) string {
		t.Helper()
		var v map[string]any
		check(json.Unmarshal(w.Body.Bytes(), &v))
		return v[key].(string)
	}
	tag := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		v := w.Header().Get("ETag")
		require(v != "", "missing ETag")
		return v
	}
	call("POST", preview, "{}", "", 401)
	call("GET", collection, "", "", 401)
	token = field(call("POST", "/console/v1/auth/login", `{"email":"owner@example.test","password":"test login credentials"}`, "", 200), "access_token")
	draftBody := func(source string) string {
		return fmt.Sprintf(`{"name":"effort","sdk_version":1,"source":%q}`, source)
	}
	const source = `transform({configSchema:{type:"object",properties:{effort:{type:"string",enum:["high","low"]}}},request(req,ctx){req.set("reasoning.effort",ctx.config.effort)}});`
	bad := draftBody(`transform({`)
	initial := rt.View()
	created := call("POST", collection, bad, "", 201)
	id := field(created, "id")
	path := collection + "/" + id
	history := path + "/versions"
	preflight := history + "?dry_run=true"
	activation := path + "/active-version"
	call("POST", history, `{}`, tag(created), 422)
	saved := call("PUT", path, draftBody(source), tag(created), 200)
	require(initial == rt.View(), "draft reloaded runtime")
	call("POST", history, `{}`, tag(created), 409)
	call("POST", preflight, `{}`, tag(created), 409)
	first := call("POST", history, `{}`, tag(saved), 201)
	require(field(get(history+"/1"), "source") == source, "published source differs")
	key := [2]string{"responses", "client-model"}
	current := func() *routing.Candidate { return rt.View().Routes[key].Candidates[0] }
	capID := current().ID
	sample := fmt.Sprintf(`{"capability_id":%q,"operation":"responses","upstream_model":"upstream-alias","sdk_version":1,"source":%q,"config":{"effort":"high"},"request":{"model":"client-model","input":"hi"}}`, capID, source)
	require(strings.Contains(call("POST", preview, sample, "", 200).Body.String(), `"effort":"high"`), "draft preview missing effort")
	bindPath := "/console/v1/routing/capabilities/" + capID + "/scripts"
	bindTag := tag(get(bindPath))
	bind := func(effort string) string {
		return fmt.Sprintf(`{"bindings":[{"script_id":%q,"enabled":true,"config":{"effort":%q}},{"script_id":%q,"enabled":true,"config":{"effort":"low"}}]}`, id, effort, id)
	}
	call("PUT", bindPath, `{"bindings":null}`, bindTag, 422)
	call("PUT", bindPath, bind("medium"), bindTag, 422)
	bound := call("PUT", bindPath, bind("high"), bindTag, 200)
	call("PUT", bindPath, `{"bindings":[]}`, bindTag, 409)
	call("PUT", activation, `{"version":null}`, tag(first), 409)
	old := current()
	require(len(old.Scripts) == 2 && old.Scripts[0].Program != nil && strings.Contains(string(old.Scripts[0].Config), "high") && strings.Contains(string(old.Scripts[1].Config), "low"), "binding order or compilation")
	oldSession := routing.SessionFor(rt.View().Authenticate("local-parity-only"), old)
	check(svc.Reload(ctx))
	require(rt.View().Accepts(oldSession) && current().Scripts[0].Program == old.Scripts[0].Program, "unrelated reload retired script state")
	old = current()
	rejected := call("PUT", path, draftBody(strings.ReplaceAll(source, "high", "medium")), tag(get(path)), 200)
	problem := call("POST", preflight, `{}`, tag(rejected), 422)
	require(field(problem, "stage") == "config" && field(problem, "path") == "effort" && strings.Contains(field(problem, "error"), capID+" position 0"), "bad position was not identified")
	require(call("POST", history, `{}`, tag(rejected), 422).Body.String() == problem.Body.String(), "publication and preflight disagree")
	require(old == current(), "incompatible publication took effect")
	expanded := call("PUT", path, draftBody(strings.ReplaceAll(source, `"high"`, `"high","medium"`)), tag(rejected), 200)
	validated := call("POST", preflight, `{}`, tag(expanded), 200)
	require(strings.TrimSpace(validated.Body.String()) == `{"valid":true}` && tag(validated) == tag(expanded), "unexpected preflight response")
	require(old == current() && tag(get(path)) == tag(expanded) && validated.Header().Get("X-Configuration-Outcome") == "", "preflight changed script state")
	var audits int
	check(db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='publish' AND object_id=$1`, id).Scan(&audits))
	require(audits == 1, "preflight recorded a publication")
	call("POST", history+"?dry_run=typo", `{}`, tag(expanded), 422)
	published := call("POST", history, `{}`, tag(expanded), 201)
	require(current().Scripts[0].Version == 2 && old.Scripts[0].Version == 1 && !rt.View().Accepts(oldSession), "old plan changed or session not retired")
	require(field(get(history+"?limit=1"), "next_cursor") == "2" && strings.Contains(get(history+"?cursor=2").Body.String(), `"version":1`), "version pagination")
	require(strings.Contains(get(collection).Body.String(), `"reference_count":2`), "reference count")
	check(db.QueryRow(`SELECT 1 FROM audit_logs WHERE action='publish' AND actor_role='admin' AND correlation_id=$1 AND object_id=$2`, field(published, "correlation_id"), id).Scan(new(int)))
	beforeConfig := routing.SessionFor(rt.View().Authenticate("local-parity-only"), current())
	changed := call("PUT", bindPath, bind("medium"), tag(bound), 200)
	require(!rt.View().Accepts(beforeConfig), "config-only update did not retire old evidence")
	call("PUT", activation, `{"version":1}`, tag(get(path)), 422)
	mixed := strings.Replace(bind("high"), `"enabled":true`, `"enabled":false`, 1)
	call("PUT", bindPath, mixed, tag(changed), 200)
	rolled := call("PUT", activation, `{"version":1}`, tag(get(path)), 200)
	require(current().Scripts[0].Version == 1, "rollback not applied")
	brokenDraft := call("PUT", path, bad, tag(rolled), 200)
	_, err = db.Exec(`UPDATE transform_script_versions SET sdk_version=999 WHERE script_id=$1 AND version=1`, id)
	check(err)
	hot := rt.Current()
	other := [2]string{"chat_completion", "client-model"}
	second := "/console/v1/routing/capabilities/" + hot.Routes[other].Candidates[0].ID + "/scripts"
	pending := call("PUT", second, `{"bindings":[]}`, tag(get(second)), 503)
	require(pending.Header().Get("X-Configuration-Outcome") == "pending" && rt.Current() == hot && rt.View() == nil, "reload failure was not pending")
	rt = new(routing.Runtime)
	svc.Runtime = rt
	mux = ui.Handler(db, sqlite, svc.Reload, svc)
	require(errors.Is(svc.Reload(ctx), routing.ErrScriptLoad), "broken script loaded")
	snap := rt.View()
	k := snap.Authenticate("local-parity-only")
	require(!rt.State().CanPick(snap.Routes[key], k, routing.Preference{}) && rt.State().CanPick(snap.Routes[other], k, routing.Preference{}), "cold load did not isolate broken capability")
	call("PUT", activation, `{"version":null}`, tag(brokenDraft), 200)
	require(len(current().Scripts) == 0 && rt.Status().LastError == "" && rt.State().CanPick(rt.View().Routes[key], k, routing.Preference{}), "cannot recover by disabling")
	kept := tag(get(bindPath))
	additional := call("POST", collection, draftBody(source), "", 201)
	otherID := field(additional, "id")
	appendBinding := func(scriptID string) string {
		return strings.TrimSuffix(mixed, `]}`) + fmt.Sprintf(`,{"script_id":%q,"enabled":true,"config":{"effort":"low"}}]}`, scriptID)
	}
	call("PUT", bindPath, appendBinding(otherID), kept, 422)
	call("POST", collection+"/"+otherID+"/versions", `{}`, tag(additional), 201)
	call("PUT", bindPath, appendBinding(id), kept, 422)
	call("PUT", bindPath, bind("high"), kept, 422)
	call("PUT", bindPath, strings.Replace(mixed, "high", "low", 1), kept, 422)
	call("PUT", bindPath, appendBinding(otherID), kept, 200)
	require(len(current().Scripts) == 1 && current().Scripts[0].ScriptID == otherID, "disabled script ran after append")
	require(strings.Contains(get(path).Body.String(), `"reference_count":2`), "disabled references dropped")
	call("PUT", bindPath, `{"bindings":[]}`, tag(get(bindPath)), 200)
	require(strings.Contains(get(bindPath).Body.String(), `"bindings":[]`), "empty array did not clear bindings")
}
