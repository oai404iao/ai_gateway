package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"github.com/oai404iao/ai_gateway/migrations"
)

type configTxKey struct{}

func BeginConfigTx(ctx context.Context, db *sql.DB, opts *sql.TxOptions) (*sql.Tx, error) {
	return db.BeginTx(context.WithValue(ctx, configTxKey{}, true), opts)
}

func Open(ctx context.Context, url string) (*sql.DB, error) {
	if strings.HasPrefix(url, "sqlite:") {
		return openSQLite(ctx, url)
	}
	if !strings.HasPrefix(url, "postgres://") && !strings.HasPrefix(url, "postgresql://") {
		return nil, errors.New("unsupported database URL")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL configuration")
	}
	if err = preparePostgres(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

var ErrHistory = errors.New("incompatible database identity or migration history; use a fresh Go database or a matching backup")
var ErrTransportConflict = errors.New("mixed Go/Rust transports: unify anonymous channels and unify or split shared credentials before upgrading")

func migrationError(version int, err error) error {
	if strings.Contains(err.Error(), "mixed_transport_kinds_unify_or_split_before_upgrade") {
		return ErrTransportConflict
	}
	return fmt.Errorf("migration %d: %w", version, err)
}

type migration struct {
	description, statement string
	checksum               []byte
}

func loadMigrations(sqlite bool) ([]migration, error) {
	prefix := ""
	if sqlite {
		prefix = "sqlite/"
	}
	names, err := fs.Glob(migrations.Files, prefix+"*.sql")
	if err != nil || len(names) == 0 {
		return nil, ErrHistory
	}
	var entries []migration
	for i, path := range names {
		name, ok := strings.CutPrefix(path, fmt.Sprintf("%s%04d_", prefix, i+1))
		if !ok {
			return nil, ErrHistory
		}
		data, err := migrations.Files.ReadFile(path)
		if err != nil {
			return nil, err
		}
		desc := strings.ReplaceAll(strings.TrimSuffix(name, ".sql"), "_", " ")
		var sum []byte
		if sqlite {
			h := sha256.Sum256(data)
			sum = h[:]
		} else {
			h := sha512.Sum384(data)
			sum = h[:]
		}
		entries = append(entries, migration{desc, string(data), sum})
	}
	return entries, nil
}

func migrate(ctx context.Context, tx *sql.Tx, sqlite, empty bool) error {
	entries, err := loadMigrations(sqlite)
	if err != nil {
		return err
	}
	query := `SELECT version,description,checksum,success FROM public._sqlx_migrations ORDER BY version`
	insert := `INSERT INTO public._sqlx_migrations(version,description,checksum,success,execution_time) VALUES($1,$2,$3,true,$4)`
	if sqlite {
		query = `SELECT version,description,checksum,1 FROM _gateway_sqlite_migrations ORDER BY version`
		insert = `INSERT INTO _gateway_sqlite_migrations(version,description,checksum) VALUES(?,?,?)`
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	applied := 0
	for rows.Next() {
		var version int
		var desc string
		var sum []byte
		var ok bool
		if err := rows.Scan(&version, &desc, &sum, &ok); err != nil {
			return err
		}
		if !ok || version != applied+1 || applied >= len(entries) || desc != entries[applied].description || !bytes.Equal(sum, entries[applied].checksum) {
			return ErrHistory
		}
		applied++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if applied == 0 && !empty {
		return ErrHistory
	}
	if !empty {
		if err := checkBaseline(ctx, tx, sqlite, applied); err != nil {
			return err
		}
	}
	for i := applied; i < len(entries); i++ {
		m := entries[i]
		start := time.Now()
		if _, err = tx.ExecContext(ctx, m.statement); err != nil {
			return migrationError(i+1, err)
		}
		args := []any{i + 1, m.description, m.checksum}
		if !sqlite {
			args = append(args, time.Since(start).Nanoseconds())
		}
		if _, err = tx.ExecContext(ctx, insert, args...); err != nil {
			return err
		}
	}
	if applied == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO system_settings(setting_key,value) VALUES('forwarding_policy',$1)`, forwarding.Defaults())
		return err
	}
	return nil
}

// The two 0001 schemas share business column order and widths. Only a verified
// later history can extend those prefixes. Always include every primary key
// column and the entire identity and migration tables in the fingerprint.
func checkBaseline(ctx context.Context, tx *sql.Tx, sqlite bool, applied int) error {
	const tables = `WITH baseline(tbl,width) AS (VALUES
 ('api_key_channel_grants',3),('api_key_policies',7),('api_key_policy_channel_grants',3),('api_keys',17),('audit_logs',12),
 ('channel_capabilities',20),('channel_identity_registry',5),('config_templates',7),('credential_quota_history',10),
 ('credential_quota_snapshots',9),('group_identity_registry',4),('model_capability_candidates',5),('model_capability_tiers',5),
 ('model_operation_rules',6),('model_routing_profiles',4),('model_rule_identity_registry',4),('models',19),
 ('oauth_credentials',25),('oauth_flows',11),('provider_settings',5),('proxies',9),('quota_reset_events',11),
 ('registration_invitation_codes',13),('request_intents',8),('request_logs',55),('request_metering_facts',39),
 ('request_settlements',5),('routing_groups',6),('session_channel_bindings',6),
 ('spend_leaderboard_entries',8),('spend_leaderboard_periods',5),
 ('system_settings',3),('upstream_accesses',14),('upstream_channels',16),('upstream_credentials',13),
 ('user_group_quota_visibility',3),('user_groups',9),('user_invitations',8),('user_sessions',10),('users',19),`
	want := "008524d28e392b3b8eca1c76d217cdb2ff9308073f9ecc5e55c230c5b826ec95"
	query := tables + `('_sqlx_migrations',NULL),('_gateway_database_identity',NULL))
 SELECT string_agg(concat_ws(':',t.relname,c.attname,format_type(c.atttypid,c.atttypmod),
 c.attnotnull::int,coalesce(array_position(p.conkey,c.attnum),0),c.attgenerated),chr(10) ORDER BY t.relname COLLATE "C",c.attnum)
 FROM baseline b JOIN pg_catalog.pg_class t ON t.relname=b.tbl JOIN pg_catalog.pg_attribute c ON c.attrelid=t.oid
 LEFT JOIN pg_catalog.pg_constraint p ON p.conrelid=t.oid AND p.contype='p'
 WHERE t.relnamespace='public'::regnamespace AND t.relkind='r' AND c.attnum>0 AND NOT c.attisdropped
 AND ($1=1 OR b.width IS NULL OR c.attnum<=b.width OR c.attnum=ANY(p.conkey))`
	if sqlite {
		want = "d359e92d7831bbea95229dea3043ce0989be2dcc1208df1f6e1a500b7f176e56"
		query = tables + `('_gateway_sqlite_identity',NULL),('_gateway_sqlite_migrations',NULL))
 SELECT group_concat(t.name||':'||c.name||':'||c.type||':'||c."notnull"||':'||c.pk||':'||c.hidden,
 char(10) ORDER BY t.name,c.cid) FROM baseline b JOIN sqlite_schema t ON t.name=b.tbl, pragma_table_xinfo(t.name) c
 WHERE t.type='table' AND (?=1 OR b.width IS NULL OR c.cid<b.width OR c.pk<>0)`
	}
	var columns string
	if err := tx.QueryRowContext(ctx, query, applied).Scan(&columns); err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(columns))) != want {
		return ErrHistory
	}
	if sqlite {
		return nil
	}
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT current_schema()='public'
 AND EXISTS (SELECT FROM pg_catalog.pg_constraint WHERE conrelid='public._sqlx_migrations'::regclass
             AND contype='p' AND conname='_sqlx_migrations_pkey')
 AND EXISTS (SELECT FROM pg_catalog.pg_constraint WHERE conrelid='public._gateway_database_identity'::regclass
             AND contype='p' AND conname='_gateway_database_identity_pkey')
 AND (SELECT count(*)=1 AND bool_and(singleton AND database_id <> '00000000-0000-0000-0000-000000000000'::uuid)
      FROM public._gateway_database_identity)`).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrHistory
	}
	return nil
}

func preparePostgres(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, `SELECT pg_catalog.pg_advisory_lock($1)`, int64(0x4149475742415345)); err != nil {
		return err
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_catalog.pg_advisory_unlock($1)`, int64(0x4149475742415345))
	}()
	entries, err := loadMigrations(false)
	if err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var history bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relnamespace='public'::regnamespace AND relname='_sqlx_migrations' AND relkind='r')`).Scan(&history); err != nil {
		return err
	}
	if !history {
		var empty bool
		if err = tx.QueryRowContext(ctx, emptyPostgres).Scan(&empty); err != nil {
			return err
		}
		if !empty {
			return ErrHistory
		}
		if _, err = tx.ExecContext(ctx, createPostgresHistory); err != nil {
			return err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT version,description,checksum,success FROM public._sqlx_migrations ORDER BY version`)
	if err != nil {
		return err
	}
	applied := 0
	for rows.Next() {
		var version int
		var desc string
		var sum []byte
		var ok bool
		if err := rows.Scan(&version, &desc, &sum, &ok); err != nil {
			rows.Close()
			return err
		}
		if !ok || version != applied+1 || applied >= len(entries) || desc != entries[applied].description || !bytes.Equal(sum, entries[applied].checksum) {
			rows.Close()
			return ErrHistory
		}
		applied++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if applied == 0 && history {
		return ErrHistory
	}
	if history {
		if err := checkBaseline(ctx, tx, false, applied); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for i := applied; i < len(entries); i++ {
		m := entries[i]
		mtx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		start := time.Now()
		if _, err = mtx.ExecContext(ctx, m.statement); err != nil {
			mtx.Rollback()
			return migrationError(i+1, err)
		}
		if _, err = mtx.ExecContext(ctx, `INSERT INTO public._sqlx_migrations(version,description,checksum,success,execution_time) VALUES($1,$2,$3,true,$4)`, i+1, m.description, m.checksum, time.Since(start).Nanoseconds()); err != nil {
			mtx.Rollback()
			return err
		}
		if i == 0 {
			if _, err = mtx.ExecContext(ctx, `INSERT INTO system_settings(setting_key,value) VALUES('forwarding_policy',$1)`, forwarding.Defaults()); err != nil {
				mtx.Rollback()
				return err
			}
		}
		if err = mtx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

const createPostgresHistory = `CREATE TABLE public._sqlx_migrations(version BIGINT PRIMARY KEY,description TEXT NOT NULL,installed_on TIMESTAMPTZ NOT NULL DEFAULT now(),success BOOLEAN NOT NULL,checksum BYTEA NOT NULL,execution_time BIGINT NOT NULL)`

const emptyPostgres = `WITH observability AS (SELECT oid FROM pg_catalog.pg_extension WHERE extname='pg_stat_statements'),
             extension_objects AS (
                SELECT 'pg_catalog.pg_extension'::regclass AS classid, oid AS objid FROM observability
                UNION ALL SELECT classid, objid FROM pg_catalog.pg_depend
                  WHERE refclassid='pg_catalog.pg_extension'::regclass AND deptype='e'
                    AND refobjid IN (SELECT oid FROM observability))
             SELECT NOT EXISTS(SELECT 1 FROM pg_catalog.pg_depend
                WHERE refclassid='pg_catalog.pg_namespace'::regclass AND refobjid='public'::regnamespace
                  AND (classid,objid) NOT IN (SELECT classid,objid FROM extension_objects))
             AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_namespace
                WHERE nspname !~ '^pg_' AND nspname NOT IN ('public','information_schema'))
             AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_largeobject_metadata)`
