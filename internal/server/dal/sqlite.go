package dal

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"connie/internal/server/model"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Transaction is the shared handle passed to DAL operations within one request.
type Transaction = sql.Tx

func IsMissing(err error) bool          { return errors.Is(err, sql.ErrNoRows) }
func TransactionAborted(err error) bool { return errors.Is(err, sql.ErrTxDone) || CommitRejected(err) }

type Store struct {
	DB          *sql.DB
	Attachments MessageAttachments
}

func Open(dbPath, messageAttachments string) (*Store, string, error) {
	stage := "storage_paths"

	path, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, stage, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, stage, err
	}
	attachmentDir, err := prepareStorageDir(messageAttachments)
	if err != nil {
		return nil, stage, err
	}
	dsn := url.URL{Scheme: "file", Path: path}
	dsn.RawQuery = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate"
	stage = "sqlite_open"
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, stage, err
	}
	db.SetMaxOpenConns(1)

	return &Store{DB: db, Attachments: MessageAttachments{Dir: attachmentDir}}, "", nil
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

func (s *Store) CheckHealth(ctx context.Context) error {
	if err := s.DB.PingContext(ctx); err != nil {
		return model.ClassifiedFailure{Err: err, Reason: "sqlite_ping"}
	}
	return probeWritable(s.Attachments.Dir)
}

func (s *Store) Initialize(paired bool, wake func(daemon string), failed func(stage string)) (epoch string, existing bool, err error) {
	if err := probeWritable(s.Attachments.Dir); err != nil {
		return "", false, err
	}
	err = TransactEvents(context.Background(), s.DB, func(tx *sql.Tx) error {
		var initErr error
		existing, initErr = initializeSchema(tx)
		if initErr != nil {
			return initErr
		}
		epoch, initErr = ServerEpoch(tx)
		if initErr == nil && paired {
			return RetireUnverifiedGrants(tx)
		}
		return initErr
	}, wake, failed)
	return epoch, existing, err
}

func initializeSchema(tx *sql.Tx) (existing bool, err error) {
	err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='collab_space')").Scan(&existing)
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

func probeWritable(dir string) error {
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

// TransactEvents notifies only the affected Daemons, after the transaction commits.
func TransactEvents(ctx context.Context, db *sql.DB, apply func(tx *sql.Tx) error, wake func(daemon string), failed func(stage string)) error {
	changes := make(EventChanges)
	err := Transact(ctx, db, func(tx *sql.Tx) error { return changes.Track(tx, apply) }, failed)
	if err == nil {
		for daemon := range changes {
			wake(daemon)
		}
	}
	return err
}
