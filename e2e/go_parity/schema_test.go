package e2e

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sqlite3 "github.com/ncruces/go-sqlite3"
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
	checkSchema(t, "SQLite tables", schemaRows(t, sq, `SELECT name FROM pragma_table_list WHERE schema='main' AND type='table'
 AND name NOT IN ('sqlite_schema','sqlite_sequence','_gateway_sqlite_identity','_gateway_sqlite_migrations','_gateway_codex_operations') ORDER BY name`), tables)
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
		checkSchema(t, "PostgreSQL tables", schemaRows(t, pg, `SELECT tablename::text FROM pg_tables WHERE schemaname='public' AND tablename NOT IN ('_sqlx_migrations','_gateway_journal_identity') ORDER BY tablename COLLATE "C"`), tables)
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
		checkSchema(t, "format order", schemaRows(t, sq, `SELECT value FROM (SELECT 'open_ai_images' AS value UNION ALL SELECT 'open_ai_responses' UNION ALL SELECT 'open_ai_chat_completions') ORDER BY value COLLATE ag_api_format`), schemaRows(t, pg, `SELECT v::text FROM unnest(enum_range(NULL::api_format)) v`))
	})
	t.Run("SQLiteChecks", func(t *testing.T) { checkSQLiteConstraints(t, sq) })
}

func checkSQLiteConstraints(t *testing.T, db *sql.DB) {
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []string{
		`INSERT INTO users(id,display_name) VALUES(ag_md5_uuid('user'),'Parity')`,
		`INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions) VALUES(ag_md5_uuid('key'),ag_md5_uuid('user'),'Parity','test-only','active','["proxy"]')`,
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
