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
	"github.com/oai404iao/ai_gateway/migrations"
)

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

var errHistory = errors.New("incompatible migration history")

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
		return nil, errHistory
	}
	var entries []migration
	for i, path := range names {
		name, ok := strings.CutPrefix(path, fmt.Sprintf("%s%04d_", prefix, i+1))
		if !ok {
			return nil, errHistory
		}
		data, err := migrations.Files.ReadFile(path)
		if err != nil {
			return nil, err
		}
		desc := strings.ReplaceAll(strings.TrimSuffix(name, ".sql"), "_", " ")
		var sum []byte
		if sqlite {
			if i == 0 {
				desc = "gateway baseline"
			}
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
			return errHistory
		}
		applied++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if applied == 0 && !empty {
		return errHistory
	}
	for i := applied; i < len(entries); i++ {
		m := entries[i]
		start := time.Now()
		if _, err = tx.ExecContext(ctx, m.statement); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		args := []any{i + 1, m.description, m.checksum}
		if !sqlite {
			args = append(args, time.Since(start).Nanoseconds())
		}
		if _, err = tx.ExecContext(ctx, insert, args...); err != nil {
			return err
		}
	}
	return nil
}

func preparePostgres(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_catalog.pg_advisory_xact_lock($1)`, int64(0x4149475742415345)); err != nil {
		return err
	}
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
			return errHistory
		}
		if _, err = tx.ExecContext(ctx, `CREATE TABLE public._sqlx_migrations(version BIGINT PRIMARY KEY,description TEXT NOT NULL,installed_on TIMESTAMPTZ NOT NULL DEFAULT now(),success BOOLEAN NOT NULL,checksum BYTEA NOT NULL,execution_time BIGINT NOT NULL)`); err != nil {
			return err
		}
	}
	if err = migrate(ctx, tx, false, !history); err != nil {
		return err
	}
	return tx.Commit()
}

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
