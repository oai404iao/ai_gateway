package probe

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func TestQueuedFailureAfterEdit(t *testing.T) {
	exerciseQueuedFailure(t, testutil.SQLite(t), true)
}
func TestQueuedFailureAfterEditPostgres(t *testing.T) {
	exerciseQueuedFailure(t, testutil.Postgres(t), false)
}
func seedRoute(t *testing.T, db *sql.DB, sqlite bool) {
	models := "ARRAY['wire']::text[]"
	if sqlite {
		models = `'["wire"]'`
	}
	seed := `INSERT INTO routing_groups(id,name) VALUES('@id','group');
 INSERT INTO group_identity_registry(id,label,created_at,canonical_group_id) SELECT id,name,created_at,id FROM routing_groups;
 INSERT INTO proxies(id,name,proxy_url) VALUES('@id','proxy','http://127.0.0.1:8123');
 INSERT INTO config_templates(id,name,document) VALUES('@id','template','{}');
 INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES('@id','access','general','https://example.invalid');
 INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls,provider_kind,proxy_id) VALUES('@id','fixture','bearer','fixture','["https://example.invalid"]','general','@id');
 INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name) VALUES('@id','@id','@id','@id','channel');
 INSERT INTO channel_capabilities(id,channel_id,enabled,operation,auto_disable_allowed,config_template_id,available_models) VALUES('@id','@id',TRUE,'responses',TRUE,'@id',` + models + `);
 INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id) SELECT id,'x',created_at,channel_id,id FROM channel_capabilities;
 INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at) VALUES('@id','wire','test',1000000,'1','1','1','1','2026-01-01T00:00:00.000000Z');
 INSERT INTO model_routing_profiles(id,model_id) VALUES('@id','@id');
 INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) VALUES('@id','@id','responses',TRUE);
 INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) VALUES('@id','@id','responses',0,'weighted_random');
 INSERT INTO model_capability_candidates(tier_id,operation,target_operation,capability_id,upstream_model,weight) VALUES('@id','responses','responses','@id','wire',1)`
	_, err := db.Exec(strings.ReplaceAll(seed, "@id", id))
	must(t, err)
	setProbePolicy(t, db, sqlite, "off", []int{503})
}

func exerciseQueuedFailure(t *testing.T, db *sql.DB, sqlite bool) {
	seedRoute(t, db, sqlite)
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	for name, edit := range map[string]string{
		"proxy":         `UPDATE proxies SET proxy_url='http://127.0.0.1:8124',updated_at=ag_now()`,
		"template":      `UPDATE config_templates SET document='{"version":1,"api_format":"open_ai_responses","request_json":[{"op":"add","path":"/store","value":false}]}',updated_at=ag_now()`,
		"channelABA":    `UPDATE upstream_channels SET binding_revision='@new',updated_at=ag_now()`,
		"metadata":      `UPDATE upstream_channels SET filter_client_metadata=TRUE,updated_at=ag_now()`,
		"capability":    `UPDATE channel_capabilities SET request_compression='zstd',revision='@new',updated_at=ag_now()`,
		"access":        `UPDATE upstream_accesses SET connect_timeout_ms=1000,revision='@new',updated_at=ag_now()`,
		"credential":    `UPDATE upstream_credentials SET secret='rotated',revision='@new',updated_at=ag_now()`,
		"policy":        `UPDATE system_settings SET value=` + map[bool]string{true: `json_set(value,'$.automatic_disable.error_status_codes',json('[503,504]'))`, false: `jsonb_set(value,'{automatic_disable,error_status_codes}','[503,504]')`}[sqlite] + `,updated_at=ag_now()`,
		"manualRestore": `UPDATE channel_capabilities SET auto_disabled=TRUE,auto_disable_reason='newer report',auto_disable_at=ag_now(),revision='00000000-0000-4000-8000-000000000125',updated_at=ag_now(); UPDATE channel_capabilities SET auto_disabled=FALSE,auto_disable_reason=NULL,auto_disable_at=NULL,revision='@new',updated_at=ag_now()`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			_, err := db.Exec(`UPDATE channel_capabilities SET auto_disabled=FALSE,auto_disable_at=NULL,auto_disable_reason=NULL,updated_at=` + now)
			must(t, err)
			var before int
			must(t, db.QueryRow(`SELECT count(*) FROM audit_logs WHERE action='auto_disable'`).Scan(&before))
			rt := new(routing.Runtime)
			must(t, rt.Reload(ctx, db, sqlite))
			w := New(db, sqlite, rt, "", nil)
			c := rt.Current().Routes[[2]string{"responses", "wire"}].Candidates[0]
			if c.Disable == nil || c.Disable.Version.Revision != c.Revision {
				t.Fatal("missing snapshot binding")
			}
			w.Report(c.Disable, 503, "")
			if n, _ := w.QueueLoad(); n != 1 {
				t.Fatal(n)
			}
			_, err = db.Exec(strings.NewReplacer("ag_now()", now, "@new", uuid.NewString()).Replace(edit))
			must(t, err)
			must(t, rt.Reload(ctx, db, sqlite))
			must(t, w.transition(ctx, <-w.queue, nil))
			var disabled bool
			var audits int
			must(t, db.QueryRow(`SELECT auto_disabled,(SELECT count(*) FROM audit_logs WHERE action='auto_disable') FROM channel_capabilities WHERE id=$1`, id).Scan(&disabled, &audits))
			if disabled || audits != before {
				t.Fatalf("stale 503: auto_disabled=%t auto_disable audits=%d", disabled, audits-before)
			}
		})
	}
}

func TestProbeTransport(t *testing.T) {
	for _, tc := range []struct {
		name, override, before, after string
	}{
		{"anonymous", "", "go", "rust"},
		{"inherit", "", "go", "rust"},
		{"go", "go", "go", "go"},
		{"rust", "rust", "rust", "rust"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := testutil.SQLite(t)
			seedRoute(t, db, true)
			_, err := db.Exec(`UPDATE channel_capabilities SET test_model='wire',test_pricing_model_id=id,updated_at=ag_now()`)
			must(t, err)
			if tc.name == "anonymous" {
				_, err = db.Exec(`UPDATE upstream_channels SET credential_id=NULL,updated_at=ag_now()`)
			} else if tc.override != "" {
				_, err = db.Exec(`UPDATE upstream_credentials SET transport_kind=$1,updated_at=ag_now()`, tc.override)
			}
			must(t, err)
			setProbePolicy(t, db, true, "global", []int{503})
			rt := new(routing.Runtime)
			w := New(db, true, rt, "", nil)
			check := func(want string) *routing.DisableBinding {
				t.Helper()
				must(t, rt.Publish(ctx, db, true))
				c := rt.View().Routes[[2]string{"responses", "wire"}].Candidates[0]
				a, err := w.prepare(ctx, id, w.activeSchedule())
				must(t, err)
				a.body.Close()
				if c.Transport != want || c.Disable.Transport != want || a.lease.Transport != want {
					t.Fatalf("relay=%s binding=%s probe=%s, want %s", c.Transport, c.Disable.Transport, a.lease.Transport, want)
				}
				return a.lease.Disable
			}
			before := check(tc.before)
			w.Report(before, 503, "")
			if n, _ := w.QueueLoad(); n != 1 {
				t.Fatal("probe failure not queued")
			}
			testutil.SetDefaultTransport(t, db, true, "rust")
			after := check(tc.after)
			unchanged := tc.before == tc.after
			if (before.Version == after.Version) != unchanged {
				t.Fatal("probe version did not track the effective transport")
			}
			must(t, w.transition(ctx, <-w.queue, nil))
			if testBinding(t, w, id).Disabled != unchanged {
				t.Fatal("queued probe failure did not match the effective transport")
			}
		})
	}
}

func TestProbeHealth(t *testing.T) {
	exerciseProbeHealth(t, testutil.SQLite(t), true)
}
func TestProbeHealthPostgres(t *testing.T) { exerciseProbeHealth(t, testutil.Postgres(t), false) }
func exerciseProbeHealth(t *testing.T, db *sql.DB, sqlite bool) {
	seedRoute(t, db, sqlite)
	now := "now()"
	if sqlite {
		now = "ag_now()"
	}
	exec := func(t *testing.T, stmt string) {
		t.Helper()
		_, err := db.Exec(strings.NewReplacer("@now", now, "@id", id, "@revision", uuid.NewString()).Replace(stmt))
		must(t, err)
	}
	exec(t, `UPDATE channel_capabilities SET test_model='wire',test_pricing_model_id='@id',updated_at=@now`)
	setProbePolicy(t, db, sqlite, "failure_only", []int{503})
	ctx := t.Context()
	for _, tc := range []struct {
		dim  string
		fail func(*routing.Lease, *routing.Settings)
		edit string
	}{
		{"path", (*routing.Lease).ConnectionFailed, `UPDATE upstream_accesses SET connect_timeout_ms=2100,revision='@revision',updated_at=@now`},
		{"execution", (*routing.Lease).ExecutionFailed, `UPDATE upstream_credentials SET secret='rotated',revision='@revision',updated_at=@now`},
		{"metadata", (*routing.Lease).ExecutionFailed, `UPDATE upstream_channels SET filter_client_metadata=TRUE,updated_at=@now`},
	} {
		t.Run(tc.dim, func(t *testing.T) {
			rt := new(routing.Runtime)
			s := rt.State()
			rt.SetReconciler(s.Reconcile)
			must(t, rt.Reload(ctx, db, sqlite))
			w := New(db, sqlite, rt, "", nil)
			pick := func() *routing.Lease {
				return s.Pick(rt.Current().Routes[[2]string{"responses", "wire"}], &routing.Key{Groups: []string{id}}, nil, routing.Preference{})
			}
			l := pick()
			cfg := rt.Current().Settings
			cfg.Health.Threshold, cfg.Health.Cooldown = 1, 300
			w.Report(l.Disable, 503, "")
			must(t, w.transition(ctx, <-w.queue, nil))
			a, err := w.prepare(ctx, id, cfg.Test)
			must(t, err)
			tc.fail(l, &cfg)
			l.Release()
			must(t, rt.Reload(ctx, db, sqlite))
			if _, err = w.prepare(ctx, id, cfg.Test); !errors.Is(err, provider.ErrUnavailable) {
				t.Errorf("probe during cooldown: %v", err)
			}
			must(t, w.transition(ctx, report{version: a.lease.Disable.Version}, a))
			if !testBinding(t, w, id).Disabled {
				t.Error("recovered despite cooldown")
			}
			exec(t, `UPDATE channel_capabilities SET auto_disabled=FALSE,auto_disable_at=NULL,auto_disable_reason=NULL,revision='@revision',updated_at=@now`)
			must(t, rt.Publish(ctx, db, sqlite))
			if pick() != nil {
				t.Fatal("selected before cooldown elapsed")
			}
			exec(t, tc.edit)
			must(t, rt.Publish(ctx, db, sqlite))
			fresh := pick()
			if fresh == nil {
				t.Fatal("changed execution configuration inherited cooldown")
			}
			fresh.Release()
		})
	}
}
