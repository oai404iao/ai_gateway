package testutil

import (
	"database/sql"
	"os"
	"strings"
	"testing"
)

func ParityDB(t *testing.T, base, operation string) (*sql.DB, string) {
	t.Helper()
	var dsn, file string
	sqlite := os.Getenv("AI_GATEWAY_LEDGER_TEST_POSTGRES") == ""
	if sqlite {
		dsn, file = sqliteDSN(t), "seed_sqlite.sql"
	} else {
		dsn, file = PostgresDSN(t), "seed.sql"
	}
	db := open(t, dsn)
	seed, err := os.ReadFile("../../e2e/go_parity/" + file)
	check(t, err)
	query := strings.NewReplacer(":'mock'", "'"+base+"'", ":mock", "'"+base+"'", "chat_completion", operation, "parity-model", "client-model").Replace(string(seed))
	_, err = db.ExecContext(t.Context(), query)
	check(t, err)
	if os.Getenv("GATEWAY_TEST_TRANSPORT_SOCKET") != "" {
		SetDefaultTransport(t, db, sqlite, "rust")
	}
	return db, dsn
}

func SetDefaultTransport(t *testing.T, db *sql.DB, sqlite bool, kind string) {
	t.Helper()
	value, now := `jsonb_set(value,'{upstream,default_transport}',to_jsonb($1::text))`, "now()"
	if sqlite {
		value, now = `json_set(value,'$.upstream.default_transport',$1)`, "ag_now()"
	}
	_, err := db.ExecContext(t.Context(), `UPDATE system_settings SET value=`+value+`,updated_at=`+now+` WHERE setting_key='forwarding_policy'`, kind)
	check(t, err)
}
