//go:build !linux

package store

import (
	"context"
	"database/sql"
	"errors"
)

func openSQLite(context.Context, string) (*sql.DB, error) {
	return nil, errors.New("SQLite requires Linux")
}
func OpenSQLiteReader(context.Context, *sql.DB) (*sql.DB, error) {
	return nil, errors.New("SQLite requires Linux")
}
func BackupSQLite(context.Context, string, string) error {
	return errors.New("SQLite requires Linux")
}
func RestoreSQLite(context.Context, string, string) error {
	return errors.New("SQLite requires Linux")
}
func VerifySQLiteRestore(context.Context, string, string) error {
	return errors.New("SQLite requires Linux")
}
