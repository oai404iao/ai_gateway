package testutil

import (
	"database/sql"
	"os"
	"strings"
	"testing"
)

func ParityDB(t *testing.T, base, operation string) (*sql.DB, string) {
	t.Helper()
	var dsn, file, now string
	if os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES") == "" {
		dsn, file, now = sqliteDSN(t), "seed_sqlite.sql", "ag_now()"
	} else {
		dsn, file, now = PostgresDSN(t), "seed.sql", "now()"
	}
	db := open(t, dsn)
	seed, err := os.ReadFile("../../e2e/go_parity/" + file)
	check(t, err)
	query := strings.NewReplacer(":'mock'", "'"+base+"'", ":mock", "'"+base+"'", "chat_completion", operation, "parity-model", "client-model").Replace(string(seed))
	_, err = db.ExecContext(t.Context(), query)
	check(t, err)
	if os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET") != "" {
		_, err = db.ExecContext(t.Context(), `UPDATE upstream_accesses SET transport_kind='rust',updated_at=`+now)
		check(t, err)
	}
	return db, dsn
}
