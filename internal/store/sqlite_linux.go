package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	sqlite "github.com/ncruces/go-sqlite3"
	sqliteDriver "github.com/ncruces/go-sqlite3/driver"
	"github.com/oai404iao/ai_gateway/internal/forwarding"
	"golang.org/x/sys/unix"
)

var errIdentity = errors.New("unsafe SQLite path or database identity mismatch")

const (
	sqliteIdentityVersion = 3
	sqliteApplicationID   = 0x41494757
)

type sqliteOwner struct {
	driver.Connector
	dir, file, marker *os.File
	id                string
	fresh             bool
	pendingWAL        bool
}

func (o *sqliteOwner) Close() error {
	var err error
	for _, f := range []*os.File{o.marker, o.file, o.dir} {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
	}
	return err
}

func safeFile(info os.FileInfo) bool {
	st := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && info.Mode().Perm() == 0600 && st.Nlink == 1 && st.Uid == uint32(os.Geteuid())
}

func (o *sqliteOwner) verify() error {
	for _, f := range []*os.File{o.dir, o.file, o.marker} {
		st, err := os.Lstat(f.Name())
		if err != nil {
			return err
		}
		orig, err := f.Stat()
		if err != nil || !os.SameFile(st, orig) {
			return errIdentity
		}
		if f == o.dir {
			if !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
				return errIdentity
			}
		} else if !safeFile(st) {
			return errIdentity
		}
	}
	var buf [37]byte
	n, _ := o.marker.ReadAt(buf[:], 0)
	if string(buf[:n]) != o.id {
		return errIdentity
	}
	return nil
}

type sqliteConn struct {
	sqliteDriver.Conn
	driver.ExecerContext
	driver.NamedValueChecker
	owner *sqliteOwner
	clock time.Time
}

func (c *sqliteConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil || ctx.Value(configTxKey{}) != true {
		return tx, err
	}
	return sqliteConfigTx{tx, c, ctx}, nil
}

type sqliteConfigTx struct {
	driver.Tx
	conn *sqliteConn
	ctx  context.Context
}

func (tx sqliteConfigTx) Commit() error {
	// ncruces restores the previous interrupt context on return from BeginTx.
	raw := tx.conn.Raw()
	old := raw.SetInterrupt(tx.ctx)
	defer raw.SetInterrupt(old)
	err := tx.Tx.Commit()
	if err != nil && !raw.GetAutocommit() {
		return errors.Join(err, driver.ErrBadConn)
	}
	return err
}

func (c *sqliteConn) ResetSession(context.Context) error {
	c.clock = time.Time{}
	if err := c.owner.verify(); err != nil {
		return driver.ErrBadConn
	}
	return nil
}

func (o *sqliteOwner) Connect(ctx context.Context) (driver.Conn, error) {
	return o.connect(ctx, o.Connector)
}

type sqliteReader struct {
	driver.Connector
	owner *sqliteOwner
}

func (r sqliteReader) Connect(ctx context.Context) (driver.Conn, error) {
	return r.owner.connect(ctx, r.Connector)
}

// OpenSQLiteReader borrows the database's file locks. Close the reader before db.
func OpenSQLiteReader(ctx context.Context, db *sql.DB) (*sql.DB, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var owner *sqliteOwner
	err = conn.Raw(func(raw any) error {
		c, ok := raw.(*sqliteConn)
		if !ok {
			return errIdentity
		}
		owner = c.owner
		return nil
	})
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: owner.file.Name(), RawQuery: "mode=ro&_txlock=deferred"}
	connector, err := (&sqliteDriver.SQLite{}).OpenConnector(uri.String())
	if err != nil {
		return nil, err
	}
	reader := sql.OpenDB(sqliteReader{connector, owner})
	reader.SetMaxOpenConns(1)
	return reader, nil
}

func (o *sqliteOwner) connect(ctx context.Context, connector driver.Connector) (driver.Conn, error) {
	if err := o.verify(); err != nil {
		return nil, err
	}
	dc, err := connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	wrapped := &sqliteConn{Conn: dc.(sqliteDriver.Conn), ExecerContext: dc.(driver.ExecerContext), NamedValueChecker: dc.(driver.NamedValueChecker), owner: o}
	raw := wrapped.Raw()
	// During crash recovery, use a private WAL index and leave the WAL in
	// place on close. Only a compatible database gets a normal connection.
	if o.pendingWAL {
		if _, err = raw.Config(sqlite.DBCONFIG_NO_CKPT_ON_CLOSE, true); err == nil {
			err = raw.Exec(`PRAGMA locking_mode=EXCLUSIVE`)
		}
	}
	if err == nil {
		err = registerFunctions(raw, &wrapped.clock)
	}
	if err == nil {
		err = raw.Exec(`PRAGMA busy_timeout=5000; PRAGMA trusted_schema=OFF; PRAGMA synchronous=FULL; PRAGMA foreign_keys=ON; PRAGMA recursive_triggers=ON; PRAGMA temp_store=FILE; PRAGMA read_uncommitted=OFF;`)
	}
	if err != nil {
		dc.Close()
		return nil, err
	}
	return wrapped, nil
}

func (o *sqliteOwner) acquire(path string) error {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_txlock=immediate"}
	connector, err := (&sqliteDriver.SQLite{}).OpenConnector(uri.String())
	if err != nil {
		return err
	}
	o.Connector = connector
	parent := filepath.Dir(path)
	real, err := filepath.EvalSymlinks(parent)
	if err != nil || real != parent {
		return errIdentity
	}
	o.dir, err = os.Open(parent)
	if err != nil {
		return err
	}
	st, err := o.dir.Stat()
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errIdentity
	}
	var fs unix.Statfs_t
	if err = unix.Fstatfs(int(o.dir.Fd()), &fs); err != nil {
		return err
	}
	switch uint64(fs.Type) {
	case 0xef53, 0x58465342, 0x9123683e, 0x794c7630, 0x01021994:
	default:
		return errIdentity
	}
	if err = unix.Flock(int(o.dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	flags := os.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		st, e := os.Lstat(path + suffix)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || !safeFile(st) {
			return errIdentity
		}
		if suffix == "-wal" {
			o.pendingWAL = true
		}
	}
	if _, e := os.Lstat(path); os.IsNotExist(e) {
		if _, e := os.Lstat(path + ".identity"); !os.IsNotExist(e) {
			return errIdentity
		}
	}
	o.file, err = os.OpenFile(path, flags|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	st, err = o.file.Stat()
	if err != nil || !safeFile(st) {
		return errIdentity
	}
	if err = unix.Flock(int(o.file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	marker := path + ".identity"
	o.marker, err = os.OpenFile(marker, flags, 0)
	if os.IsNotExist(err) && st.Size() == 0 {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, e := os.Lstat(path + suffix); !os.IsNotExist(e) {
				return errIdentity
			}
		}
		o.marker, err = os.OpenFile(marker, flags|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		o.id = uuid.NewString()
		o.fresh = true
		if _, err = o.marker.WriteString(o.id); err != nil {
			return err
		}
	} else if err != nil {
		return errIdentity
	} else {
		// The identity is committed before WAL is enabled. Check only these
		// fixed header fields here: even closing SQLite can checkpoint an old WAL.
		var header [12]byte
		if _, err := o.file.ReadAt(header[:], 60); err != nil ||
			binary.BigEndian.Uint32(header[:4]) != sqliteIdentityVersion || binary.BigEndian.Uint32(header[8:]) != sqliteApplicationID {
			return ErrHistory
		}
		var buf [36]byte
		if _, err = o.marker.ReadAt(buf[:], 0); err != nil {
			return errIdentity
		}
		o.id = string(buf[:])
		if !validUUID(o.id) || o.id == uuid.Nil.String() {
			return errIdentity
		}
	}
	if err = o.verify(); err != nil {
		return err
	}
	if err = o.marker.Sync(); err != nil {
		return err
	}
	return o.dir.Sync()
}

func sqlitePath(dsn string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil || !strings.HasPrefix(dsn, "sqlite:///") || u.Host != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path == "/" || filepath.Clean(u.Path) != u.Path || strings.ContainsAny(u.Path, "\x00\\?#") || strings.Contains(u.Path+"/", "/:memory:/") {
		return "", errIdentity
	}
	return u.Path, nil
}

func openSQLite(ctx context.Context, dsn string) (*sql.DB, error) {
	path, err := sqlitePath(dsn)
	if err != nil {
		return nil, err
	}
	return openSQLitePath(ctx, path, false)
}

var disableSQLiteTemplateForTest bool

func sqliteTemplateCachePath() (string, error) {
	entries, err := loadMigrations(true)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, m := range entries {
		h.Write([]byte(m.description))
		h.Write(m.checksum)
	}
	for _, k := range identityObjects {
		h.Write([]byte(identityDDL[k]))
	}
	return filepath.Join(os.TempDir(), "ai-gateway-sqlite-tpl-"+hex.EncodeToString(h.Sum(nil)[:12])+".sqlite"), nil
}

var getSQLiteTemplate = sync.OnceValues(func() ([]byte, error) {
	cachePath, err := sqliteTemplateCachePath()
	if err == nil {
		if data, err := os.ReadFile(cachePath); err == nil && len(data) > 0 {
			return data, nil
		}
	}
	dir, err := os.MkdirTemp("", "ai-gateway-sqlite-tpl-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	tplPath := filepath.Join(dir, "tpl.sqlite")
	db, err := openSQLitePathFresh(context.Background(), tplPath, false)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(`DROP TRIGGER gateway_identity_no_update`); err == nil {
		_, err = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode=DELETE;`)
	}
	if err = errors.Join(err, db.Close()); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(tplPath)
	if err != nil {
		return nil, err
	}
	if cachePath != "" {
		tmp := cachePath + "." + uuid.NewString()
		if os.WriteFile(tmp, data, 0600) == nil && os.Rename(tmp, cachePath) != nil {
			os.Remove(tmp)
		}
	}
	return data, nil
})

func openSQLitePath(ctx context.Context, path string, currentOnly bool) (*sql.DB, error) {
	if testing.Testing() && !disableSQLiteTemplateForTest && !currentOnly {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return openSQLitePathFromTemplate(ctx, path)
		}
	}
	return openSQLitePathFresh(ctx, path, currentOnly)
}

func openSQLitePathFromTemplate(ctx context.Context, path string) (*sql.DB, error) {
	tplBytes, err := getSQLiteTemplate()
	if err != nil {
		return nil, err
	}
	owner := new(sqliteOwner)
	if err = owner.acquire(path); err != nil {
		owner.Close()
		return nil, err
	}
	if !owner.fresh {
		owner.Close()
		return nil, errIdentity
	}
	if _, err = owner.file.WriteAt(tplBytes, 0); err != nil {
		owner.Close()
		return nil, err
	}
	db := sql.OpenDB(owner)
	db.SetMaxOpenConns(1)
	if err = finalizeClonedSQLite(ctx, db, owner.id); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func finalizeClonedSQLite(ctx context.Context, db *sql.DB, id string) error {
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE _gateway_sqlite_identity SET database_id=? WHERE singleton=1`, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, identityDDL["gateway_identity_no_update"]); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return enableWAL(ctx, c)
}

func enableWAL(ctx context.Context, c *sql.Conn) error {
	var mode string
	if err := c.QueryRowContext(ctx, `PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return errors.New("SQLite WAL unavailable")
	}
	return nil
}

func openSQLitePathFresh(ctx context.Context, path string, currentOnly bool) (*sql.DB, error) {
	if currentOnly {
		st, err := os.Lstat(path)
		if err != nil || !safeFile(st) || st.Size() == 0 {
			return nil, errIdentity
		}
	}
	owner := new(sqliteOwner)
	if err := owner.acquire(path); err != nil {
		owner.Close()
		return nil, err
	}
	db := sql.OpenDB(owner)
	db.SetMaxOpenConns(1)
	if owner.pendingWAL {
		db.SetMaxIdleConns(0)
	}
	if err := installSQLite(ctx, db, owner, currentOnly); err != nil {
		db.Close()
		return nil, err
	}
	if owner.pendingWAL {
		owner.pendingWAL = false
		db.SetMaxIdleConns(1)
		if err := db.PingContext(ctx); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

var identityObjects = []string{"_gateway_sqlite_identity", "_gateway_sqlite_migrations", "gateway_identity_no_update", "gateway_identity_no_delete"}

var identityDDL = map[string]string{
	"_gateway_sqlite_identity": `CREATE TABLE _gateway_sqlite_identity (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    database_id TEXT NOT NULL
) STRICT`,
	"_gateway_sqlite_migrations": `CREATE TABLE _gateway_sqlite_migrations (
    version INTEGER PRIMARY KEY CHECK (version > 0),
    description TEXT NOT NULL,
    checksum BLOB NOT NULL CHECK (length(checksum) = 32)
) STRICT`,
	"gateway_identity_no_update": `CREATE TRIGGER gateway_identity_no_update BEFORE UPDATE ON _gateway_sqlite_identity
         BEGIN SELECT RAISE(ABORT, 'gateway_identity_immutable'); END`,
	"gateway_identity_no_delete": `CREATE TRIGGER gateway_identity_no_delete BEFORE DELETE ON _gateway_sqlite_identity
         BEGIN SELECT RAISE(ABORT, 'gateway_identity_immutable'); END`,
}

func installSQLite(ctx context.Context, db *sql.DB, owner *sqliteOwner, currentOnly bool) error {
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err = c.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var app, version, count int
	for q, out := range map[string]*int{"PRAGMA application_id": &app, "PRAGMA user_version": &version, "SELECT count(*) FROM sqlite_schema": &count} {
		if err = tx.QueryRowContext(ctx, q).Scan(out); err != nil {
			return err
		}
	}
	entries, err := loadMigrations(true)
	if err != nil {
		return err
	}
	if currentOnly {
		var n int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM _gateway_sqlite_migrations").Scan(&n); err != nil || n != len(entries) {
			return ErrHistory
		}
	}
	if owner.fresh {
		if app != 0 || version != 0 || count != 0 {
			return errIdentity
		}
		for _, name := range identityObjects {
			if _, err = tx.ExecContext(ctx, identityDDL[name]); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO _gateway_sqlite_identity VALUES (1,?)`, owner.id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `PRAGMA application_id=0x41494757;PRAGMA user_version=3`); err != nil {
			return err
		}
	} else {
		if app != sqliteApplicationID {
			return errIdentity
		}
		if version != sqliteIdentityVersion {
			return ErrHistory
		}
		for name, ddl := range identityDDL {
			var actual string
			if err = tx.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name=?", name).Scan(&actual); err != nil || actual != ddl {
				return errIdentity
			}
		}
		var actual string
		if err = tx.QueryRowContext(ctx, `SELECT database_id FROM _gateway_sqlite_identity WHERE singleton=1`).Scan(&actual); err != nil || actual != owner.id {
			return errIdentity
		}
	}
	if err = migrateSQLite(ctx, tx, entries, owner.fresh); err != nil {
		return err
	}
	var bad int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)`).Scan(&bad); err != nil {
		return err
	}
	if bad != 0 {
		return errors.New("SQLite foreign key violation")
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if err = enableWAL(ctx, c); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
		return err
	}
	for name, want := range map[string]int{"foreign_keys": 1, "synchronous": 2, "recursive_triggers": 1, "trusted_schema": 0, "busy_timeout": 5000, "temp_store": 1, "read_uncommitted": 0, "query_only": 0} {
		var got int
		if err = c.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil {
			return err
		}
		if got != want {
			return errors.New("unsafe SQLite pragma: " + name)
		}
	}
	return nil
}

func migrateSQLite(ctx context.Context, tx *sql.Tx, entries []migration, fresh bool) error {
	var err error
	applied := 0
	if !fresh {
		applied, err = appliedMigrations(ctx, tx, true, entries)
		if err != nil {
			return err
		}
	}
	for i := applied; i < len(entries); i++ {
		m := entries[i]
		if _, err = tx.ExecContext(ctx, m.statement); err != nil {
			return migrationError(i+1, err)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO _gateway_sqlite_migrations(version,description,checksum) VALUES(?,?,?)`, i+1, m.description, m.checksum); err != nil {
			return err
		}
	}
	if fresh {
		_, err = tx.ExecContext(ctx, `INSERT INTO system_settings(setting_key,value) VALUES('forwarding_policy',$1)`, forwarding.Defaults())
	}
	return err
}
