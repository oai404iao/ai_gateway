package sessionmap_test

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/sessionmap"
	"github.com/oai404iao/ai_gateway/internal/store"
	"github.com/oai404iao/ai_gateway/internal/testutil"
)

func postgresCredential(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db, id := testutil.Postgres(t), uuid.NewString()
	_, err := db.ExecContext(t.Context(), `INSERT INTO upstream_credentials (id,name,kind,secret,allowed_base_urls)
 VALUES ($1,'test','bearer','local-only','["https://api.example.test"]')`, id)
	if err != nil {
		t.Fatal(err)
	}
	return db, id
}

func waitForResolves(t *testing.T, db *sql.DB, blocker *sql.Tx, want int) {
	t.Helper()
	var pid, waiting int
	if err := blocker.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM pg_stat_activity
 WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%d of %d resolves waiting on database lock", waiting, want)
}

func TestResolveConcurrentOverlappingKeysPostgres(t *testing.T) {
	db, id := postgresCredential(t)
	ctx, s := t.Context(), sessionmap.NewStore(db)
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	// All workers must see the same misses before any of them can insert.
	if _, err = blocker.ExecContext(ctx, `LOCK TABLE credential_identity_mappings IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	var keys []sessionmap.Key
	for i := range 12 {
		for _, typ := range []sessionmap.Type{sessionmap.TypeTurn, sessionmap.TypeSession, sessionmap.TypeContextWindow} {
			keys = append(keys, sessionmap.Key{Type: typ, ClientID: fmt.Sprint(i)})
		}
	}
	const workers = 6
	type result struct {
		ids map[sessionmap.Key]string
		err error
	}
	done := make(chan result, workers)
	for i := range workers {
		go func() {
			private := sessionmap.Key{Type: sessionmap.TypeSession, ClientID: fmt.Sprintf("worker-%d", i)}
			batch := append(slices.Concat(keys[i:], keys[:i]), private)
			ids, err := s.Resolve(ctx, id, batch)
			if err == nil && ids[private] == "" {
				err = fmt.Errorf("worker %d missing its private key", i)
			}
			delete(ids, private)
			done <- result{ids, err}
		}()
	}
	waitForResolves(t, db, blocker, workers)
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	var first map[sessionmap.Key]string
	for range workers {
		r := <-done
		if r.err != nil {
			t.Error(r.err)
			continue
		}
		if first == nil {
			first = r.ids
		}
		if len(r.ids) != len(keys) || !maps.Equal(first, r.ids) {
			t.Error("concurrent first inserts did not converge")
		}
	}
}

func TestResolveDuringCredentialDeletionPostgres(t *testing.T) {
	for _, order := range []string{"delete-first", "resolve-after-delete-snapshot"} {
		t.Run(order, func(t *testing.T) {
			db, id := postgresCredential(t)
			ctx, s := t.Context(), sessionmap.NewStore(db)
			tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			resolve := func() error {
				_, err := s.Resolve(ctx, id, []sessionmap.Key{{Type: sessionmap.TypeSession, ClientID: "new"}})
				return err
			}
			if order == "resolve-after-delete-snapshot" {
				if _, err = tx.ExecContext(ctx, `SELECT id FROM upstream_credentials WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
				if err := resolve(); err != nil {
					t.Fatal(err)
				}
			}
			_, err = tx.ExecContext(ctx, `UPDATE upstream_credentials SET deleted_at=now(), enabled=false, secret=NULL WHERE id=$1`, id)
			if err == nil {
				_, err = tx.ExecContext(ctx, `DELETE FROM credential_identity_mappings WHERE credential_id=$1`, id)
			}
			done := make(chan error, 1)
			if order == "delete-first" {
				if err != nil {
					t.Fatal(err)
				}
				go func() { done <- resolve() }()
				waitForResolves(t, db, tx, 1)
			}
			if err == nil {
				err = tx.Commit()
			}
			if order == "resolve-after-delete-snapshot" && store.IsConflict(err) {
				return // The stale deletion must not commit without seeing the new mapping.
			}
			if err != nil {
				t.Fatal(err)
			}
			if order == "delete-first" {
				if err := <-done; !errors.Is(err, sessionmap.ErrUnavailable) {
					t.Fatalf("stale Resolve returned %v", err)
				}
			}
			var count int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM credential_identity_mappings WHERE credential_id=$1`, id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("deleted credential has %d mappings, err=%v", count, err)
			}
		})
	}
}
