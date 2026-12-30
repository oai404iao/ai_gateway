package e2e

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestCredentialTransportMigration(t *testing.T) {
	cases := []string{"maintenance", "anonymous", "mixed_credential", "mixed_anonymous"}
	for _, name := range cases {
		t.Run("SQLite/"+name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			checkTransportMigration(t, "sqlite://"+filepath.Join(dir, "gateway.sqlite"), name)
		})
	}
	t.Run("Postgres", func(t *testing.T) {
		parityBinary(t)
		dsn, query := temporaryPostgres(t)
		for _, name := range cases {
			t.Run(name, func(t *testing.T) {
				query("CREATE DATABASE "+name, "")
				checkTransportMigration(t, strings.Replace(dsn, "/postgres?", "/"+name+"?", 1), name)
			})
		}
	})
}

func checkTransportMigration(t *testing.T, dsn, scenario string) {
	db, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Restore the pre-transport schema and history, keeping the store's database identity.
	history, previous := "_sqlx_migrations", "6"
	driver, rawDSN := "pgx", dsn
	if path, sqlite := strings.CutPrefix(dsn, "sqlite://"); sqlite {
		history, previous = "_gateway_sqlite_migrations", "5"
		driver, rawDSN = "sqlite3", "file:"+path+"?mode=ro"
	}
	exec("DELETE FROM " + history + " WHERE version > " + previous)
	exec(`ALTER TABLE upstream_credentials DROP COLUMN transport_kind`)
	exec(`ALTER TABLE oauth_flows DROP COLUMN transport_kind`)
	exec(`DELETE FROM system_settings WHERE setting_key='forwarding_policy'`)
	legacy := strings.NewReplacer(`"default_transport"`, `"maintenance_transport"`, `"go"`, `"rust"`).Replace(forwarding.Defaults())
	exec(`INSERT INTO system_settings(setting_key,value) VALUES('forwarding_policy',$1)`, legacy)

	group := uuid.NewString()
	exec(`INSERT INTO routing_groups(id,name) VALUES($1,'group')`, group)
	exec(`INSERT INTO users(id,display_name) VALUES($1,'admin')`, group)
	exec(`INSERT INTO oauth_flows(id,actor_user_id,label,quota_threshold_percent,state_hash,code_verifier,expires_at,provider_kind)
 VALUES($1,$1,'pending',90,$2,$3,'2035-01-01T00:00:00.000000Z','codex')`, group, make([]byte, 32), strings.Repeat("v", 43))
	for _, name := range []string{"go", "rust", "unbound"} {
		exec(`INSERT INTO upstream_credentials(id,name,kind,allowed_base_urls,secret,revision)
 VALUES($1,$2,'bearer','["https://example.test"]','test',$1)`, uuid.NewString(), name)
	}
	exec(`INSERT INTO upstream_credentials(id,name,kind,enabled,deleted_at,revision)
 VALUES($1,'deleted','bearer',false,'2024-01-01T00:00:00.000000Z',$1)`, uuid.NewString())
	exec(`INSERT INTO credential_quota_snapshots(credential_id,provider_kind,credential_revision,schema_version,observed_at,fresh_until,snapshot_json)
 SELECT id,provider_kind,revision,2,'2026-07-01T00:00:00.000000Z','2026-07-01T01:00:00.000000Z','{"observed_at":"2026-07-01T00:00:00Z"}'
 FROM upstream_credentials WHERE deleted_at IS NULL`)
	for _, kind := range []string{"go", "rust"} {
		exec(`INSERT INTO upstream_accesses(id,name,provider_kind,base_url,transport_kind)
 VALUES($1,$2,'general','https://example.test',$3)`, uuid.NewString(), kind, kind)
	}
	exec(`INSERT INTO upstream_accesses(id,name,provider_kind,base_url,transport_kind,enabled,deleted_at)
 VALUES($1,'gone','general','https://example.test','rust',false,'2024-01-01T00:00:00.000000Z')`, uuid.NewString())
	bind := func(access, credential string, enabled bool, deletedAt any) {
		exec(`INSERT INTO upstream_channels(id,group_id,name,access_id,credential_id,enabled,deleted_at)
 VALUES($1,$2,$3,(SELECT id FROM upstream_accesses WHERE name=$4),
 (SELECT id FROM upstream_credentials WHERE name=$5),$6,$7)`, uuid.NewString(), group, uuid.NewString(), access, credential, enabled, deletedAt)
	}
	bind("rust", "rust", true, nil)
	bind("go", "go", true, nil)
	bind("go", "go", false, nil)
	bind("rust", "go", false, "2024-01-01T00:00:00.000000Z")
	bind("gone", "go", false, nil)
	if scenario == "mixed_credential" {
		bind("rust", "go", false, nil)
	}
	if scenario == "anonymous" || scenario == "mixed_anonymous" {
		bind("go", "", false, nil)
	}
	if scenario == "mixed_anonymous" {
		bind("rust", "", true, nil)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(t.Context(), dsn)
	if strings.HasPrefix(scenario, "mixed_") {
		if !errors.Is(err, store.ErrTransportConflict) {
			t.Fatalf("expected transport conflict, got %v", err)
		}
		raw, err := sql.Open(driver, rawDSN)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		checkSchema(t, "unchanged version", schemaRows(t, raw, "SELECT max(version) FROM "+history), []string{previous})
		checkSchema(t, "unchanged policy", schemaRows(t, raw, `SELECT value->'upstream'->>'maintenance_transport' FROM system_settings WHERE setting_key='forwarding_policy'`), []string{"rust"})
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defaultKind := "rust"
	want := []string{"deleted:-", "go:go", "rust:-", "unbound:-"}
	if scenario == "anonymous" {
		defaultKind = "go"
		want = []string{"deleted:-", "go:-", "rust:rust", "unbound:rust"}
	}
	checkSchema(t, "new default", schemaRows(t, db, `SELECT value->'upstream'->>'default_transport' FROM system_settings
 WHERE setting_key='forwarding_policy' AND value->'upstream'->'maintenance_transport' IS NULL`), []string{defaultKind})
	checkSchema(t, "credentials and revisions", schemaRows(t, db, `SELECT name||':'||coalesce(transport_kind,'-')
 FROM upstream_credentials WHERE id=revision ORDER BY name`), want)
	snapshots, err := quota.Load(t.Context(), db, time.Date(2026, 7, 1, 0, 30, 0, 0, time.UTC))
	if err != nil || len(snapshots) != 3 {
		t.Fatalf("expected all three pre-upgrade quotas, got %d: %v", len(snapshots), err)
	}
	checkSchema(t, "pending flow", schemaRows(t, db, `SELECT label FROM oauth_flows WHERE transport_kind IS NULL`), []string{"pending"})
	checkSchema(t, "legacy accesses", schemaRows(t, db, `SELECT name||':'||transport_kind FROM upstream_accesses ORDER BY name`), []string{"go:go", "gone:rust", "rust:rust"})
	for _, q := range []string{`UPDATE upstream_credentials SET transport_kind=$1 WHERE name='unbound'`, `UPDATE oauth_flows SET transport_kind=$1`} {
		for _, valid := range []any{"go", "rust", nil} {
			exec(q, valid)
		}
		for _, invalid := range []string{"", "Go", "other"} {
			if _, err := db.Exec(q, invalid); err == nil {
				t.Fatalf("%s accepted invalid transport %q", q, invalid)
			}
		}
	}
}
