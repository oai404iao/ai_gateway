package routing

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ncruces/go-sqlite3"
	"github.com/oai404iao/ai_gateway/internal/store"
)

func TestCommitInterruptEvidence(t *testing.T) {
	if !store.CommitRejected(sqlite3.INTERRUPT) {
		t.Error("driver returned before sqlite3_exec")
	}
	for _, err := range []error{
		sqlite3.ExtendedErrorCode(sqlite3.INTERRUPT),
		fmt.Errorf("during commit: %w", sqlite3.INTERRUPT),
		context.DeadlineExceeded,
		&pgconn.PgError{Code: "25P04", SeverityUnlocalized: "FATAL", Routine: "ProcessInterrupts"},
		&pgconn.PgError{Code: "57014", SeverityUnlocalized: "ERROR", Routine: "ProcessInterrupts"},
		&pgconn.PgError{Code: "55P03", SeverityUnlocalized: "ERROR"},
	} {
		if store.CommitRejected(err) {
			t.Errorf("not proof of rejection: %T %v", err, err)
		}
	}
}
