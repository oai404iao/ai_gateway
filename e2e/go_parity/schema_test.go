package e2e

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	sqlite3 "github.com/ncruces/go-sqlite3"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/internal/store"
)

type canonicalTable struct {
	Columns, Checks, Constraints []string
	Types                        map[string]string
}

func schemaRows(t *testing.T, db *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

func checkSchema(t *testing.T, label string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", label, got, want)
	}
}

func checkPolicySeed(t *testing.T, db *sql.DB) {
	t.Helper()
	var raw []byte
	if err := db.QueryRow(`SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	policy, got, err := forwarding.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	_, want, err := forwarding.Parse([]byte(forwarding.Defaults()))
	if err != nil || !reflect.DeepEqual(got, want) || policy.Test.Mode != "off" || policy.Test.Recover || policy.Diagnostics.Capture || policy.Diagnostics.Full {
		t.Fatal("expected complete, safe forwarding policy seed", err)
	}
}

func TestPostgresRejectsBrokenBaseline(t *testing.T) {
	parityBinary(t)
	dsn, sql := temporaryPostgres(t)
	reject := func(t *testing.T) {
		t.Helper()
		db, err := store.Open(t.Context(), dsn)
		if db != nil {
			db.Close()
		}
		if !errors.Is(err, store.ErrHistory) {
			t.Fatalf("expected incompatible history, got %v", err)
		}
	}
	sql(`CREATE TABLE unrelated(id int); INSERT INTO unrelated VALUES(7)`, "")
	reject(t)
	if sql(`SELECT id FROM unrelated WHERE to_regclass('public._sqlx_migrations') IS NULL`, "") != "7" {
		t.Fatal("modified unknown database")
	}
	sql(`DROP TABLE unrelated`, "")
	db, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	sql(`CREATE TABLE saved AS TABLE _sqlx_migrations`, "")
	for name, change := range map[string]string{
		"failed":   `UPDATE _sqlx_migrations SET success=false`,
		"checksum": `UPDATE _sqlx_migrations SET checksum=''`,
		"gap":      `UPDATE _sqlx_migrations SET version=99 WHERE version=1`,
		"missing":  `DELETE FROM _sqlx_migrations`,
	} {
		t.Run(name, func(t *testing.T) {
			sql(change, "")
			const history = `SELECT * FROM _sqlx_migrations ORDER BY version`
			before := sql(history, "")
			reject(t)
			if sql(history, "") != before {
				t.Fatal("changed rejected history")
			}
			sql(`TRUNCATE _sqlx_migrations; INSERT INTO _sqlx_migrations TABLE saved`, "")
		})
	}
	sql(`ALTER TABLE _sqlx_migrations DROP CONSTRAINT _sqlx_migrations_pkey`, "")
	reject(t)
	sql(`ALTER TABLE _sqlx_migrations ADD PRIMARY KEY(description)`, "")
	reject(t)
	sql(`ALTER TABLE _sqlx_migrations DROP CONSTRAINT _sqlx_migrations_pkey, ADD PRIMARY KEY(version);
        ALTER TABLE request_intents DROP COLUMN client_model`, "")
	reject(t)
	sql(`DROP TABLE request_intents`, "")
	reject(t)
}

func TestCanonicalSchema(t *testing.T) {
	raw, err := os.ReadFile("canonical-schema-inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var inventory map[string]canonicalTable
	if err := json.Unmarshal(raw, &inventory); err != nil {
		t.Fatal(err)
	}
	tables := slices.Sorted(maps.Keys(inventory))
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sq, err := store.Open(t.Context(), "sqlite://"+filepath.Join(dir, "schema.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sq.Close()
	checkPolicySeed(t, sq)
	checkSchema(t, "SQLite baseline", schemaRows(t, sq, `SELECT lower(hex(checksum)) FROM _gateway_sqlite_migrations WHERE version=1 AND description='baseline'`),
		[]string{"75e6400b08bea745d532ed706f0374d6cad199d163bb5b478ba758390b0405fc"})
	checkSchema(t, "SQLite tables", schemaRows(t, sq, `SELECT name FROM pragma_table_list WHERE schema='main' AND type='table'
 AND name NOT IN ('sqlite_schema','sqlite_sequence','_gateway_sqlite_identity','_gateway_sqlite_migrations') ORDER BY name`), tables)
	checkSchema(t, "non-STRICT tables", schemaRows(t, sq, `SELECT name FROM pragma_table_list WHERE schema='main' AND type='table' AND NOT strict AND name NOT LIKE 'sqlite_%'`), nil)
	for _, table := range tables {
		spec := inventory[table]
		var columns []string
		for _, name := range spec.Columns {
			var storage string
			switch typ := spec.Types[name]; typ {
			case "bool", "int2", "int4", "int8":
				storage = "INTEGER"
			case "bytea":
				storage = "BLOB"
			case "api_format", "api_format[]", "bpchar", "cidr", "date", "jsonb", "numeric", "text", "text[]", "timestamptz", "uuid", "uuid[]", "varchar":
				storage = "TEXT"
			default:
				t.Fatalf("no SQLite mapping for %s.%s: %s", table, name, typ)
			}
			columns = append(columns, name+":"+storage)
		}
		checkSchema(t, "SQLite "+table, schemaRows(t, sq, `SELECT name||':'||type FROM pragma_table_xinfo(?) ORDER BY cid`, table), columns)
	}
	checkSchema(t, "integrity", schemaRows(t, sq, `PRAGMA integrity_check`), []string{"ok"})
	checkSchema(t, "dangling foreign keys", schemaRows(t, sq, `SELECT "table" FROM pragma_foreign_key_check`), nil)
	checkSchema(t, "key foreign keys", schemaRows(t, sq, `SELECT "from"||':'||"table"||':'||"to"||':'||on_delete FROM pragma_foreign_key_list('api_keys') ORDER BY "from"`), []string{"deleted_by:users:id:RESTRICT", "user_id:users:id:RESTRICT"})
	checkSchema(t, "active key index", schemaRows(t, sq, `SELECT name FROM pragma_index_info('api_keys_active_user_name_idx') WHERE EXISTS(
 SELECT 1 FROM pragma_index_list('api_keys') WHERE name='api_keys_active_user_name_idx' AND "unique" AND partial) ORDER BY seqno`), []string{"user_id", "name"})
	const seeds = `SELECT CAST(id AS TEXT)||'|'||name||'|'||description||'|'||system_role FROM user_groups ORDER BY id`
	groups := schemaRows(t, sq, seeds)
	checkSchema(t, "SQLite user group seeds", groups, []string{
		"00000000-0000-0000-0000-000000000101|Default Users|Default group for newly invited users.|user",
		"00000000-0000-0000-0000-000000000102|Default Administrators|Default group for newly invited administrators.|admin",
	})
	t.Run("Postgres", func(t *testing.T) {
		parityBinary(t)
		dsn, _ := temporaryPostgres(t)
		pg, err := store.Open(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer pg.Close()
		checkPolicySeed(t, pg)
		checkSessionBindings(t, pg)
		checkSchema(t, "PostgreSQL baseline", schemaRows(t, pg, `SELECT encode(checksum,'hex') FROM _sqlx_migrations WHERE version=1 AND success AND description='baseline'`),
			[]string{"06ccd7a84eafb553e6c1292801c041fb68102de8af51fbc23f6f89212ce98e54d3803a4ac710ab9431f8e5fad9b87069"})
		checkSchema(t, "PostgreSQL tables", schemaRows(t, pg, `SELECT tablename::text FROM pg_tables WHERE schemaname='public' AND tablename NOT IN ('_sqlx_migrations','_gateway_database_identity') ORDER BY tablename COLLATE "C"`), tables)
		for _, table := range tables {
			spec := inventory[table]
			var columns []string
			for _, name := range spec.Columns {
				columns = append(columns, name+":"+spec.Types[name])
			}
			checkSchema(t, "PostgreSQL "+table, schemaRows(t, pg, `SELECT a.attname::text||':'||CASE WHEN t.typcategory='A' THEN e.typname::text||'[]' ELSE t.typname::text END
    FROM pg_attribute a JOIN pg_type t ON t.oid=a.atttypid LEFT JOIN pg_type e ON e.oid=t.typelem
    WHERE a.attrelid=$1::text::regclass AND a.attnum>0 AND NOT a.attisdropped ORDER BY a.attnum`, table), columns)
			for _, set := range []struct {
				kind  string
				names []string
			}{{"c", spec.Checks}, {"puf", spec.Constraints}} {
				got := schemaRows(t, pg, `SELECT conname::text FROM pg_constraint WHERE conrelid=$1::text::regclass AND strpos($2::text,contype::text)>0 ORDER BY conname COLLATE "C"`, table, set.kind)
				slices.Sort(set.names)
				checkSchema(t, table+" constraints "+set.kind, got, set.names)
			}
			pgFK := schemaRows(t, pg, `SELECT c.confrelid::regclass::text||':'||string_agg(a.attname::text||'='||b.attname::text,',' ORDER BY k.ord)||':'||
    CASE c.confdeltype WHEN 'c' THEN 'CASCADE' WHEN 'r' THEN 'RESTRICT' WHEN 'a' THEN 'NO ACTION' WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' END
    FROM pg_constraint c CROSS JOIN LATERAL unnest(c.conkey,c.confkey) WITH ORDINALITY k(src,dst,ord)
    JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.src JOIN pg_attribute b ON b.attrelid=c.confrelid AND b.attnum=k.dst
    WHERE c.conrelid=$1::text::regclass AND c.contype='f' GROUP BY c.oid,c.confrelid,c.confdeltype`, table)
			sqFK := schemaRows(t, sq, `SELECT "table"||':'||group_concat("from"||'='||"to",',' ORDER BY seq)||':'||on_delete FROM pragma_foreign_key_list(?) GROUP BY id`, table)
			slices.Sort(pgFK)
			slices.Sort(sqFK)
			checkSchema(t, table+" foreign keys", sqFK, pgFK)
		}
		checkSchema(t, "PostgreSQL user group seeds", schemaRows(t, pg, seeds), groups)
		const source = "ai-gateway:codex-images-group:40000000-0000-0000-0000-000000000002"
		checkSchema(t, "group UUID", schemaRows(t, sq, `SELECT ag_md5_uuid(?)`, source), schemaRows(t, pg, `SELECT md5($1::text)::uuid::text`, source))
		for _, email := range []string{"ASCII@example.test", "ÄÉΩ@example.test", "I@example.test", "straße@example.test", "İ@example.test", "ΟΣ@example.test"} {
			checkSchema(t, email, schemaRows(t, sq, `SELECT ag_lower(?)`, email), schemaRows(t, pg, `SELECT lower($1::text)`, email))
		}
		checkSchema(t, "format order", schemaRows(t, sq, `SELECT value FROM (SELECT 'gemini_generate_content' AS value UNION ALL SELECT 'anthropic_messages' UNION ALL SELECT 'open_ai_images' UNION ALL SELECT 'open_ai_responses' UNION ALL SELECT 'open_ai_chat_completions') ORDER BY value COLLATE ag_api_format`), schemaRows(t, pg, `SELECT v::text FROM unnest(enum_range(NULL::api_format)) v`))
	})
	t.Run("SQLiteChecks", func(t *testing.T) { checkSQLiteConstraints(t, sq) })
	t.Run("SQLiteSessionBindings", func(t *testing.T) { checkSessionBindings(t, sq) })
}

func checkSessionBindings(t *testing.T, db *sql.DB) {
	t.Helper()
	const id = "88628323-039a-4137-b6cc-410a222a58c9"
	for _, stmt := range []string{
		`INSERT INTO users(id,display_name) VALUES($1,'owner')`,
		`INSERT INTO api_keys(id,user_id,name,secret_value,status) VALUES($1,$1,'key','test-only','active')`,
		`INSERT INTO routing_groups(id,name) VALUES($1,'group')`,
		`INSERT INTO upstream_accesses(id,name,provider_kind,base_url) VALUES($1,'access','general','https://example.test')`,
		`INSERT INTO upstream_channels(id,group_id,access_id,name) VALUES($1,$1,$1,'channel')`,
	} {
		if _, err := db.Exec(stmt, id); err != nil {
			t.Fatal(err)
		}
	}
	checkSchema(t, "channel defaults", schemaRows(t, db, `SELECT CAST(allowed_clients AS text) FROM upstream_channels WHERE NOT lock_session AND NOT filter_client_metadata AND upstream_session_header IS NULL AND upstream_user_agent=''`), []string{"[]"})
	const insert = `INSERT INTO session_channel_bindings(api_key_id,session_digest,channel_id,locked) VALUES($1,$2,$1,true)`
	digest := make([]byte, 32)
	if _, err := db.Exec(insert, id, digest); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{digest, digest[:31], make([]byte, 33)} {
		if _, err := db.Exec(insert, id, bad); err == nil {
			t.Fatalf("accepted duplicate or invalid digest of length %d", len(bad))
		}
	}
	for _, change := range []string{"revision=0", "locked=NULL", "channel_id='00000000-0000-0000-0000-000000000099'"} {
		if _, err := db.Exec(`UPDATE session_channel_bindings SET ` + change); err == nil {
			t.Fatalf("accepted %s", change)
		}
	}
	checkSchema(t, "binding", schemaRows(t, db, `SELECT CAST(channel_id AS text) FROM session_channel_bindings WHERE locked AND revision=1 AND updated_at IS NOT NULL`), []string{id})
}

func checkSQLiteConstraints(t *testing.T, db *sql.DB) {
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []string{
		`INSERT INTO users(id,display_name) VALUES(ag_md5_uuid('user'),'Parity')`,
		`INSERT INTO api_keys(id,user_id,name,secret_value,status) VALUES(ag_md5_uuid('key'),ag_md5_uuid('user'),'Parity','test-only','active')`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	const log = `INSERT INTO request_logs(id,started_at,completed_at,user_id,api_key_id,api_format,api_operation,client_model,outcome,response_status_code)
 VALUES(ag_md5_uuid('log'),ag_now(),ag_now(),ag_md5_uuid('user'),ag_md5_uuid('key'),?,'web_search','model','succeeded',?)`
	const fact = `INSERT INTO request_metering_facts(id,started_at,completed_at,user_id,api_key_id,request_source,api_format,api_operation,request_protocol,client_model,outcome,cost_amount,peak_pricing)
 VALUES(ag_md5_uuid('fact'),ag_now(),ag_now(),ag_md5_uuid('user'),ag_md5_uuid('key'),'client',?,'responses-ws','websocket','model','failed',?,0)`
	for _, tc := range []struct {
		query, format string
		value         any
		constraint    string
	}{
		{log, "open_ai_images", 200, "request_logs_api_operation_format_check"},
		{log, "open_ai_responses", 600, "request_logs_response_status_code_check"},
		{log, "open_ai_responses", 200, ""},
		{fact, "open_ai_images", "0", "request_metering_operation_format_check"},
		{fact, "open_ai_responses", "1", "request_metering_zero_policy_check"},
		{fact, "open_ai_responses", "0", ""},
	} {
		_, err := tx.Exec(tc.query, tc.format, tc.value)
		if tc.constraint == "" {
			if err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, sqlite3.CONSTRAINT_CHECK) || !strings.HasSuffix(err.Error(), tc.constraint) {
			t.Errorf("expected %s rejection, got %v", tc.constraint, err)
		}
	}
}
