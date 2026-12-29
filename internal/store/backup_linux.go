package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const snapshotDB = "database/gateway.sqlite"

var errSnapshot = errors.New("invalid or incomplete SQLite snapshot")

type snapshotManifest struct {
	Version int                     `json:"version"`
	ID      string                  `json:"database_id"`
	Files   map[string]snapshotFile `json:"files"`
}

type snapshotFile struct {
	Size int64    `json:"bytes"`
	Sum  [32]byte `json:"sha256"`
}

func checkDirectory(path string, private bool) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path || !filepath.IsAbs(path) {
		return errSnapshot
	}
	st, err := os.Stat(path)
	if err != nil || !st.IsDir() || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Mode().Perm()&0022 != 0 || private && st.Mode().Perm() != 0700 {
		return errSnapshot
	}
	return nil
}

func lockDirectory(path string) (*os.File, error) {
	if err := checkDirectory(path, true); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func separate(paths ...string) bool {
	for i, p := range paths {
		for j, q := range paths {
			if i != j && (p == q || strings.HasPrefix(p, q+"/")) {
				return false
			}
		}
	}
	return true
}

func stage(target string) (string, error) {
	parent := filepath.Dir(target)
	if err := checkDirectory(parent, false); err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		return "", os.ErrExist
	}
	return os.MkdirTemp(parent, ".gateway-staging-")
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func publish(from, to string) error {
	if err := syncDir(from); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return syncDir(filepath.Dir(to))
}

func readSnapshotFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !safeFile(st) {
		f.Close()
		return nil, errSnapshot
	}
	return f, nil
}

func copySnapshot(ctx context.Context, from, to string) (snapshotFile, error) {
	var entry snapshotFile
	if err := ctx.Err(); err != nil {
		return entry, err
	}
	in, err := readSnapshotFile(from)
	if err != nil {
		return entry, err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return entry, err
	}
	defer out.Close()
	digest := sha256.New()
	entry.Size, err = io.Copy(io.MultiWriter(out, digest), in)
	if err != nil {
		return entry, err
	}
	copy(entry.Sum[:], digest.Sum(nil))
	return entry, out.Sync()
}

func verifySQLite(ctx context.Context, db *sql.DB) (string, error) {
	var id, check string
	if err := db.QueryRowContext(ctx, "SELECT database_id FROM _gateway_sqlite_identity").Scan(&id); err != nil {
		return "", err
	}
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		return "", errSnapshot
	}
	var busy, log, done int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &done); err != nil || busy != 0 {
		return "", errSnapshot
	}
	return id, nil
}

func BackupSQLite(ctx context.Context, dsn, destination string) error {
	path, err := sqlitePath(dsn)
	if err != nil {
		return err
	}
	target, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	if !separate(filepath.Dir(path), target) {
		return errSnapshot
	}
	db, err := openSQLitePath(ctx, path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	id, err := verifySQLite(ctx, db)
	if err != nil {
		return err
	}
	tmp, err := stage(target)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.Mkdir(filepath.Join(tmp, "database"), 0700); err != nil {
		return err
	}
	m := snapshotManifest{Version: 3, ID: id, Files: make(map[string]snapshotFile)}
	sources := map[string]string{snapshotDB: path, snapshotDB + ".identity": path + ".identity"}

	for key, src := range sources {
		entry, err := copySnapshot(ctx, src, filepath.Join(tmp, key))
		if err != nil {
			return err
		}
		m.Files[key] = entry
	}
	if err := syncDir(filepath.Join(tmp, "database")); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(tmp, "manifest.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = json.NewEncoder(f).Encode(m); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return publish(tmp, target)
}

func VerifySQLiteRestore(ctx context.Context, path, expected string) error {
	if !validUUID(expected) {
		return errIdentity
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	db, err := openSQLitePath(ctx, abs, true)
	if err != nil {
		return err
	}
	actual, err := verifySQLite(ctx, db)
	if err = errors.Join(err, db.Close()); err != nil {
		return err
	}
	if actual != expected {
		return errIdentity
	}
	return nil
}

func RestoreSQLite(ctx context.Context, source, dsn string) error {
	path, err := sqlitePath(dsn)
	if err != nil {
		return err
	}
	src, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if !separate(src, dir) {
		return errSnapshot
	}
	for _, root := range []string{src, filepath.Join(src, "database")} {
		lock, err := lockDirectory(root)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	f, err := readSnapshotFile(filepath.Join(src, "manifest.json"))
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() > 16<<20 {
		return errSnapshot
	}
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	var m snapshotManifest
	if decoder.Decode(&m) != nil || decoder.Decode(new(any)) != io.EOF || m.Version != 3 || !validUUID(m.ID) {
		return errSnapshot
	}
	for _, v := range []struct {
		dir string
		n   int
	}{{src, 2}, {filepath.Join(src, "database"), 2}} {
		entries, err := os.ReadDir(v.dir)
		if err != nil || len(entries) != v.n {
			return errSnapshot
		}
	}
	if len(m.Files) != 2 {
		return errSnapshot
	}
	dbStage, err := stage(dir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dbStage)
	tmpDB := filepath.Join(dbStage, filepath.Base(path))
	outputs := map[string]string{snapshotDB: tmpDB, snapshotDB + ".identity": tmpDB + ".identity"}

	for key, target := range outputs {
		expected, ok := m.Files[key]
		if !ok {
			return errSnapshot
		}
		entry, err := copySnapshot(ctx, filepath.Join(src, key), target)
		if err != nil {
			return err
		}
		if entry != expected {
			return errSnapshot
		}
	}
	if err = VerifySQLiteRestore(ctx, tmpDB, m.ID); err != nil {
		return err
	}
	return publish(dbStage, dir)
}
