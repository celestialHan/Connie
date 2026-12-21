package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"connie/internal/infra/privatefs"
	_ "modernc.org/sqlite"
)

type Table string

const (
	Inbox       Table = "CollabInbox"
	Outbox      Table = "CollabOutbox"
	Router      Table = "CollabRouter"
	Worker      Table = "CollabWorker"
	Queue       Table = "CollabQueue"
	Launch      Table = "CollabLaunch"
	Host        Table = "CollabHost"
	Bindings    Table = "LocalBinding"
	Sessions    Table = "LocalSession"
	Events      Table = "LocalEvent"
	Diagnostics Table = "LocalDiagnostic"
	Recovery    Table = "LocalClaimRecovery"
)

var tables = map[Table]bool{
	Inbox: true, Outbox: true, Router: true, Worker: true, Queue: true, Launch: true, Host: true,
	Bindings: true, Sessions: true, Events: true, Diagnostics: true, Recovery: true,
}

type Store struct {
	db       *sql.DB
	outgoing chan struct{}
}
type Tx struct {
	tx       *sql.Tx
	outgoing bool
}

func Open(path string) (*Store, error) {
	if err := privatefs.CheckDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		f, err := privatefs.Open(path+suffix, os.O_RDONLY, false)
		if err == nil {
			f.Close()
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	file, err := privatefs.Open(path, os.O_CREATE|os.O_RDWR, false)
	if err != nil {
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &Store{db: db, outgoing: make(chan struct{}, 1)}
	if err := store.initialize(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) initialize() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version < 0 || version > 1 {
		return errors.New("unsupported local database version")
	}
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return errors.New("local database does not support WAL")
	}
	return s.Transaction(func(tx *Tx) error {
		for table := range tables {
			if _, err := tx.tx.Exec("CREATE TABLE IF NOT EXISTS " + string(table) + " (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT"); err != nil {
				return err
			}
		}
		_, err := tx.tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS CollabExclusiveSession ON CollabWorker(
   json_extract(record,'$.session_id')) WHERE json_extract(record,'$.state') != 'detached';
   CREATE INDEX IF NOT EXISTS LocalOutboxDeliveryKey ON CollabOutbox(
    COALESCE(json_extract(record,'$.claim_id'),json_extract(record,'$.work_id')));
   CREATE INDEX IF NOT EXISTS LocalPendingInbox ON CollabInbox(id) WHERE ` + pendingInbox + `;
   CREATE INDEX IF NOT EXISTS LocalReminder ON CollabInbox(json_extract(record,'$.remind_at'))
    WHERE json_extract(record,'$.remind_at') IS NOT NULL;
   CREATE INDEX IF NOT EXISTS LocalActiveQueue ON CollabQueue(id) WHERE ` + unfinished + `;
   CREATE INDEX IF NOT EXISTS LocalActiveLaunch ON CollabLaunch(id) WHERE ` + unfinished + `;
   CREATE INDEX IF NOT EXISTS LocalActiveRouter ON CollabRouter(id) WHERE ` + unfinished + `;
   PRAGMA user_version=1;`)
		return err
	})
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Transaction(apply func(tx *Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	local := &Tx{tx: tx}
	if err := apply(local); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if local.outgoing {
		select {
		case s.outgoing <- struct{}{}:
		default:
		}
	}
	return nil
}

func (t *Tx) Save(table Table, id string, value any) error {
	if !tables[table] || id == "" {
		return errors.New("invalid local record key")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if table == Outbox && id != "cursor" {
		t.outgoing = true
	}
	_, err = t.tx.Exec("INSERT INTO "+string(table)+" VALUES(?,?) ON CONFLICT(id) DO UPDATE SET record=excluded.record", id, string(raw))
	return err
}

func (t *Tx) Remove(table Table, id string) error {
	if !tables[table] {
		return errors.New("invalid local table")
	}
	_, err := t.tx.Exec("DELETE FROM "+string(table)+" WHERE id=?", id)
	return err
}

func (t *Tx) Get(table Table, id string, out any) (bool, error) {
	if !tables[table] {
		return false, errors.New("invalid local table")
	}
	var raw []byte
	err := t.tx.QueryRow("SELECT record FROM "+string(table)+" WHERE id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

type Record struct {
	ID   string
	JSON json.RawMessage
}

func readRows(rows *sql.Rows, err error) ([]Record, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []Record{}
	for rows.Next() {
		var row Record
		var raw []byte
		if err := rows.Scan(&row.ID, &raw); err != nil {
			return nil, err
		}
		row.JSON = json.RawMessage(raw)
		records = append(records, row)
	}
	return records, rows.Err()
}

func (s *Store) Rows(table Table) ([]Record, error) {
	if !tables[table] {
		return nil, errors.New("invalid local table")
	}
	return readRows(s.db.Query("SELECT id,record FROM " + string(table) + " ORDER BY rowid"))
}

// Keep terminal records for deduplication without decoding their history on each read.
const pendingInbox = `COALESCE(json_extract(record,'$.delivery_state'),'') IN ('','queued','dispatching')
 OR json_extract(record,'$.kind')='cooperative_inbox'`
const unfinished = `json_extract(record,'$.state') IS NOT 'completed'`

// A delayed check belongs to one membership, even if the original session
// is later attached under another identity.
func ReminderID(space, worker string, epoch int64) string {
	return "reminder:" + space + ":" + worker + ":" + strconv.FormatInt(epoch, 10)
}

// Recheck after a read in case another notification arrived between the
// page fetch and acknowledgement. Never discard a concurrent arrival.
func (s *Store) RecheckReminder(space, worker string, epoch int64) error {
	_, err := s.db.Exec(`UPDATE CollabInbox SET record=json_remove(record,'$.remind_at') WHERE id=?`, ReminderID(space, worker, epoch))
	return err
}

// A delayed startup confirmation reopens only the original instruction.
// Team resumes the handoff without starting the underlying process again.
const confirmedStart = `COALESCE(
 json_extract(x.record,'$.pending_start_seq')>0
 AND json_extract(x.record,'$.state')='running'
 AND json_extract(x.record,'$.work_id')=i.id
 AND EXISTS (SELECT 1 FROM LocalEvent e WHERE e.id=
   json_extract(x.record,'$.claim_id') || ':' || json_extract(x.record,'$.pending_start_seq')), 0)`

func (s *Store) PendingInbox() ([]Record, error) {
	// A successful handoff to a durable execution removes the original
	// instruction from dispatch. Keep claiming rows eligible for idempotent replay.
	return readRows(s.db.Query(`SELECT id,record FROM CollabInbox i WHERE ((`+pendingInbox+`) OR json_extract(record,'$.remind_at') IS NOT NULL)
 AND coalesce(json_extract(record,'$.remind_at'),0)<=?
 AND CASE json_extract(i.record,'$.kind')
 WHEN 'wake' THEN json_extract(i.record,'$.notification_only') IS 1 OR NOT EXISTS (
  SELECT 1 FROM CollabRouter x WHERE x.id=json_extract(i.record,'$.space_id') AND json_extract(x.record,'$.work_id')=i.id
   AND NOT (`+confirmedStart+`))
 WHEN 'spawn' THEN NOT EXISTS (SELECT 1 FROM CollabLaunch x WHERE x.id=json_extract(i.record,'$.spawn_id') AND NOT (`+confirmedStart+`))
 WHEN 'task' THEN NOT EXISTS (SELECT 1 FROM CollabQueue q WHERE q.id=json_extract(i.record,'$.task.task_id')
  AND json_extract(q.record,'$.state') NOT IN ('claiming','queued'))
 ELSE 1 END ORDER BY rowid`, time.Now().UnixMilli()))
}

func (s *Store) UnfinishedExecutions(table Table) ([]Record, error) {
	if table != Router && table != Queue && table != Launch {
		return nil, errors.New("invalid execution table")
	}
	return readRows(s.db.Query("SELECT id,record FROM " + string(table) + " WHERE " + unfinished + " ORDER BY rowid"))
}

// ReadyReplies returns a bounded batch without loading settled reply bodies.
func (s *Store) ReadyReplies(now time.Time) ([]Record, error) {
	return readRows(s.db.Query(`SELECT id,record FROM CollabHost
 WHERE (id GLOB 'router-reply:*' OR id GLOB 'worker-reply:*') AND json_extract(record,'$.state')='pending'
 AND COALESCE(json_extract(record,'$.next_attempt_at'),0)<=?
 ORDER BY rowid LIMIT 24`, now.UnixMilli()))
}

// ReadyOutbox returns only the oldest outstanding message for each delivery key.
func (s *Store) ReadyOutbox(now time.Time) ([]Record, error) {
	return s.ReadyOutboxFor(now, "")
}

// ReadyOutboxFor limits a startup flush to one claim without bypassing an older retry.
func (s *Store) ReadyOutboxFor(now time.Time, claim string) ([]Record, error) {
	return readRows(s.db.Query(`WITH outstanding AS (
  SELECT id,record,rowid AS position,
   COALESCE(json_extract(record,'$.claim_id'),json_extract(record,'$.work_id'),id) AS delivery_key
  FROM CollabOutbox WHERE json_type(record,'$.payload')='object'
   AND COALESCE(json_extract(record,'$.state'),'')!='quarantined'
 ), heads AS (
  SELECT MIN(position) AS position FROM outstanding GROUP BY delivery_key
 ) SELECT id,record FROM outstanding JOIN heads USING(position)
 WHERE COALESCE(json_extract(record,'$.next_attempt_at'),0)<=?
 AND (?='' OR json_extract(record,'$.claim_id')=?)
 ORDER BY position LIMIT 24`, now.UnixMilli(), claim, claim))
}

type Scan struct {
	CooperativeNotices bool            `json:"cooperative_notices,omitempty"`
	Origin             string          `json:"origin,omitempty"`
	Identity           json.RawMessage `json:"identity,omitempty"`
	Checkpoint         int64           `json:"cursor"`
	Epoch              string          `json:"server_epoch"`
	Page               string          `json:"next_page_cursor,omitempty"`
	PendingEpoch       string          `json:"pending_epoch,omitempty"`
}

func (s *Store) Scan() (scan Scan, err error) {
	err = s.Transaction(func(t *Tx) error { _, err := t.Get(Outbox, "cursor", &scan); return err })
	return
}

// SavePage commits the inbox and scan metadata together. The caller supplies a
// new checkpoint only after the final page. Existing work retains its state.
func (s *Store) SavePage(scan Scan, items, claims []Record) error {
	return s.Transaction(func(t *Tx) error {
		for _, item := range items {
			if item.ID == "" || !json.Valid(item.JSON) {
				return errors.New("invalid inbox item")
			}
			if _, err := t.tx.Exec(`INSERT INTO CollabInbox VALUES(?,?) ON CONFLICT(id) DO UPDATE SET record=excluded.record
   WHERE json_extract(excluded.record,'$.kind')='spawn'
   AND json_extract(CollabInbox.record,'$.delivery_state') IS NULL
   AND NOT EXISTS (SELECT 1 FROM CollabLaunch WHERE id=json_extract(excluded.record,'$.spawn_id'))`, item.ID, string(item.JSON)); err != nil {
				return err
			}
		}
		for _, claim := range claims {
			if err := t.Save(Recovery, claim.ID, claim.JSON); err != nil {
				return err
			}
		}
		return t.Save(Outbox, "cursor", scan)
	})
}

type Completion struct {
	Result         json.RawMessage `json:"result,omitempty"`
	Stopped        json.RawMessage `json:"stopped,omitempty"`
	WithoutResult  bool            `json:"without_result,omitempty"`
	ReleasePending bool            `json:"release_pending"`
	Released       bool            `json:"released"`
}

// ObserveCompletion records separately verified facts. The durable pending
// release can be retried with the claim ID as the host's idempotency key.
func (s *Store) ObserveCompletion(claim, kind string, proof json.RawMessage) error {
	return s.observeCompletion(claim, kind, proof, false)
}

// ObserveStoppedWithoutResult records terminal evidence for a turn with no summary.
func (s *Store) ObserveStoppedWithoutResult(claim string, proof json.RawMessage) error {
	return s.observeCompletion(claim, "stopped", proof, true)
}

func (s *Store) observeCompletion(claim, kind string, proof json.RawMessage, withoutResult bool) error {
	if !json.Valid(proof) || string(proof) == "null" {
		return errors.New("invalid completion evidence")
	}
	return s.Transaction(func(t *Tx) error {
		var c Completion
		key := "completion:" + claim
		if _, err := t.Get(Host, key, &c); err != nil {
			return err
		}
		var slot *json.RawMessage
		switch kind {
		case "result":
			slot = &c.Result
		case "stopped":
			slot = &c.Stopped
		default:
			return errors.New("invalid completion kind")
		}
		if len(*slot) > 0 {
			old, _ := json.Marshal(*slot)
			next, _ := json.Marshal(proof)
			if string(old) != string(next) {
				return errors.New("conflicting completion evidence")
			}
			if !withoutResult || c.WithoutResult {
				return nil
			}
		}
		*slot = proof
		c.WithoutResult = c.WithoutResult || withoutResult
		c.ReleasePending = !c.Released && (c.WithoutResult || len(c.Result) > 0) && len(c.Stopped) > 0
		return t.Save(Host, key, c)
	})
}

func (s *Store) ConfirmRelease(claim string) error {
	return s.Transaction(func(t *Tx) error {
		var c Completion
		key := "completion:" + claim
		if _, err := t.Get(Host, key, &c); err != nil {
			return err
		}
		if c.Released {
			return nil
		}
		if !c.ReleasePending {
			return errors.New("completion evidence is incomplete")
		}
		c.ReleasePending = false
		c.Released = true
		return t.Save(Host, key, c)
	})
}

// Outgoing is signalled after commit. Multiple writes can share a notification.
func (s *Store) Outgoing() <-chan struct{} { return s.outgoing }

// Only the first outstanding event per claim may wake the sender.
func (s *Store) NextEvent() (time.Time, error) {
	return s.nextAttempt(`SELECT MIN(COALESCE(json_extract(record,'$.next_attempt_at'),0))
 FROM CollabOutbox WHERE rowid IN (
 SELECT MIN(rowid) FROM CollabOutbox WHERE json_type(record,'$.payload')='object'
 AND COALESCE(json_extract(record,'$.state'),'')!='quarantined'
 GROUP BY COALESCE(json_extract(record,'$.claim_id'),json_extract(record,'$.work_id'),id))`)
}

func (s *Store) NextReply() (time.Time, error) {
	return s.nextAttempt(`SELECT MIN(COALESCE(json_extract(record,'$.next_attempt_at'),0))
 FROM CollabHost WHERE (id GLOB 'router-reply:*' OR id GLOB 'worker-reply:*') AND json_extract(record,'$.state')='pending'`)
}

func (s *Store) nextAttempt(query string) (time.Time, error) {
	var deadline sql.NullInt64
	if err := s.db.QueryRow(query).Scan(&deadline); err != nil || !deadline.Valid {
		return time.Time{}, err
	}
	return time.UnixMilli(deadline.Int64), nil
}
