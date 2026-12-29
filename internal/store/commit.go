package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ncruces/go-sqlite3"
)

// CommitRejected reports only errors that prove the transaction did not commit.
func CommitRejected(err error) bool {
	if e, ok := err.(*pgconn.PgError); ok {
		switch e.Code {
		case "40001", "40P01", "23503", "23505", "23P01":
			return true
		case "25P03":
			return e.SeverityUnlocalized == "FATAL" && e.Routine == "ProcessInterrupts"
		case "55P03":
			// Nested SQL in a deferred trigger runs before RecordTransactionCommit.
			return e.SeverityUnlocalized == "ERROR" && e.Routine == "ProcessInterrupts" && e.Where != ""
		}
	}
	// Only the raw ErrorCode is returned before sqlite3_exec, not execution errors.
	if err == sqlite3.INTERRUPT {
		return true
	}
	// pgx can report a retryable "conn closed" while reading a COMMIT reply.
	// Only its already-done context timeout proves cancellation before send.
	if pgconn.Timeout(err) && pgconn.SafeToRetry(err) && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return true
	}
	return err == pgx.ErrTxCommitRollback || errors.Is(err, sqlite3.CONSTRAINT_FOREIGNKEY) || errors.Is(err, sqlite3.BUSY)
}

func IsConflict(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "40001" || pg.Code == "40P01" || pg.Code == "23505"
	}
	return errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) || errors.Is(err, sqlite3.CONSTRAINT_PRIMARYKEY)
}
