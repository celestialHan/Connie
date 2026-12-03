package dal

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	mockdal "connie/internal/server/dal/mock"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func Open(dbPath, artifacts, messageAttachments string) (*sql.DB, string, MessageAttachments, string, error) {
	stage := "storage_paths"

	path, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, "", MessageAttachments{}, stage, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, "", MessageAttachments{}, stage, err
	}
	dir, err := prepareStorageDir(artifacts)
	if err != nil {
		return nil, "", MessageAttachments{}, stage, err
	}
	attachmentDir, err := prepareStorageDir(messageAttachments)
	if err != nil {
		return nil, "", MessageAttachments{}, stage, err
	}
	if dir == attachmentDir {
		return nil, "", MessageAttachments{}, stage, errors.New("artifacts and message-attachments directories must differ")
	}
	dsn := url.URL{Scheme: "file", Path: path}
	dsn.RawQuery = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate"
	stage = "sqlite_open"
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, "", MessageAttachments{}, stage, err
	}
	db.SetMaxOpenConns(1)

	return db, dir, MessageAttachments{Dir: attachmentDir}, "", nil
}

func prepareStorageDir(path string) (string, error) {
	dir, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

func Initialize(tx *sql.Tx, registry map[string][]string) (existing bool, err error) {
	existing, err = mockdal.Initialize(tx, registry)
	if err != nil {
		return
	}
	_, err = tx.Exec(`
CREATE TABLE IF NOT EXISTS feishu_nonce (
	app_id TEXT NOT NULL, nonce TEXT NOT NULL, expires_at INTEGER NOT NULL,
	PRIMARY KEY(app_id, nonce)
);
CREATE INDEX IF NOT EXISTS feishu_nonce_expiry ON feishu_nonce(expires_at);`)
	if err != nil {
		return
	}
	err = InitializeCollab(tx)
	return
}
func Transact(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error, failed func(operation string)) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		failed("begin")
		return err
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			failed("rollback")
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		failed("commit")
		return err
	}
	return nil
}

func ProbeWritable(dir string) error {
	file, err := os.CreateTemp(dir, ".probe-")
	if err != nil {
		return err
	}
	return errors.Join(file.Close(), os.Remove(file.Name()))
}

// CommitRejected identifies SQLite errors for which COMMIT could not complete.
// I/O and cancellation failures can leave the outcome uncertain.
func CommitRejected(err error) bool {
	var failure *sqlite.Error
	if !errors.As(err, &failure) {
		return false
	}
	switch failure.Code() & 0xff {
	case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED, sqlite3.SQLITE_CONSTRAINT:
		return true
	}
	return false
}
