package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func migrateObserverSource(tx *sql.Tx) error {
	var exists bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('task') WHERE name='source_kind')").Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		_, err = tx.Exec("ALTER TABLE task ADD COLUMN source_kind TEXT NOT NULL DEFAULT 'unknown' CHECK (source_kind IN ('unknown','fixture','production'))")
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec("CREATE INDEX IF NOT EXISTS task_source_kind_id ON task(source_kind,id)")
	return err
}

type observerFilter struct {
	taskID, execution, confirmation string
}

type observerSelection struct {
	kind   string
	filter observerFilter
	limit  int
}

type observerSnapshot struct {
	session, scope, source string
	selection              observerSelection
	at                     time.Time
	rows                   []json.RawMessage
	taskIDs                []string
	next                   map[int]string
	bytes                  int
	watermark              int64
	coverage               *observerCoverage
}

type observerCursor struct {
	snapshot string
	position int
}

type observerEnvelope struct {
	Data         any               `json:"data"`
	ObservedAt   time.Time         `json:"observed_at"`
	SnapshotAt   *time.Time        `json:"snapshot_at"`
	SnapshotID   string            `json:"snapshot_id,omitempty"`
	NextCursor   *string           `json:"next_cursor"`
	SourceStatus string            `json:"source_status"`
	FieldStatus  map[string]string `json:"field_status"`
	Watermark    *int64            `json:"watermark,omitempty"`
	Coverage     *observerCoverage `json:"coverage,omitempty"`
}

type observerTask struct {
	TaskID          string     `json:"task_id"`
	TaskHash        *string    `json:"task_id_hash"`
	Execution       *string    `json:"execution_state"`
	Confirmation    *string    `json:"confirmation_state"`
	Expires         *int64     `json:"confirmation_expires_at"`
	Reply           *string    `json:"reply_state"`
	CancelRequested bool       `json:"cancel_requested"`
	LastEventSeq    int64      `json:"last_event_seq"`
	Created         *time.Time `json:"created_at"`
	Updated         *time.Time `json:"updated_at"`
	Heartbeat       *time.Time `json:"heartbeat_at"`
	Online          *bool      `json:"online"`
	Progress        *int       `json:"progress"`
	Artifacts       *struct{}  `json:"artifacts"`
	Binding         *struct{}  `json:"binding"`
}

type observerStoredState struct {
	View struct {
		Confirmation confirmationView `json:"confirmation"`
		Execution    *string          `json:"execution_state"`
		Reply        struct {
			State string `json:"state"`
		} `json:"reply"`
		CancelRequested bool  `json:"cancel_requested"`
		LastEventSeq    int64 `json:"last_event_seq"`
	}
}

type observerEvent struct {
	Seq         int64   `json:"event_seq"`
	Kind        string  `json:"kind"`
	Execution   *string `json:"execution_state"`
	MessageHash *string `json:"message_id_hash"`
}

type observerCoverage struct {
	Kind    string `json:"kind"`
	First   *int64 `json:"first_event_seq"`
	Last    *int64 `json:"last_event_seq"`
	Missing bool   `json:"missing_sequences"`
}

func observerTaskID(raw []byte) string {
	h := sha256.New()
	h.Write([]byte("connie:observer:v1:task\x00"))
	h.Write(raw)
	return "t_" + hex.EncodeToString(h.Sum(nil))
}

func validObserverTaskID(key string) bool {
	return strings.HasPrefix(key, "t_") && digest.MatchString(key[2:])
}

func observerCorrelation(raw string) *string {
	if raw == "" || len(raw) > 1024 || !utf8.ValidString(raw) {
		return nil
	}
	sum := sha256.Sum256([]byte(raw))
	value := "sha256:" + hex.EncodeToString(sum[:])
	return &value
}

func observerExecution(value string) *string {
	switch value {
	case "accepted", "running", "unknown", "succeeded", "failed", "cancelled":
		return &value
	}
	return nil
}

func observerConfirmation(value string) *string {
	switch value {
	case "none", "pending", "approve", "deny", "expired":
		return &value
	}
	return nil
}

func observerReply(value string) *string {
	switch value {
	case "none", "sent", "unknown":
		return &value
	}
	return nil
}

func projectObserverTask(id []byte, state observerStoredState) observerTask {
	view := state.View
	out := observerTask{
		TaskID: observerTaskID(id), TaskHash: observerCorrelation(string(id)),
		Confirmation: observerConfirmation(view.Confirmation.State), Reply: observerReply(view.Reply.State),
		CancelRequested: view.CancelRequested, LastEventSeq: view.LastEventSeq,
	}
	if view.Execution != nil {
		out.Execution = observerExecution(*view.Execution)
	}
	if view.Confirmation.ExpiresAt != nil && *view.Confirmation.ExpiresAt > 0 && *view.Confirmation.ExpiresAt <= maxSafe {
		out.Expires = view.Confirmation.ExpiresAt
	}
	return out
}

func observerFields() map[string]string {
	return map[string]string{
		"created_at": "not_connected", "updated_at": "not_connected", "heartbeat_at": "not_connected",
		"online": "not_connected", "progress": "not_connected", "artifacts": "not_connected", "binding": "not_connected",
	}
}

func observerDetailFields(task observerTask) map[string]string {
	fields := observerFields()
	if task.Execution == nil {
		fields["execution_state"] = "unknown"
		if task.LastEventSeq == 0 {
			fields["execution_state"] = "absent"
		}
	}
	if task.Confirmation == nil {
		fields["confirmation_state"] = "unknown"
	} else if task.Expires == nil {
		fields["confirmation_expires_at"] = "absent"
	}
	if task.Reply == nil {
		fields["reply_state"] = "unknown"
	}
	return fields
}

func (s *Server) observerQuery(r *http.Request, session string, now time.Time) (*observerEnvelope, error) {
	o := &s.observer
	parts := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/observe/v1/"), "/")
	if len(parts) > 3 || parts[0] != "tasks" || (len(parts) == 3 && parts[2] != "events") {
		return nil, notFound
	}
	selection := observerSelection{kind: "list", limit: 30}
	if len(parts) > 1 {
		if !validObserverTaskID(parts[1]) {
			return nil, notFound
		}
		selection.kind = "detail"
		selection.filter.taskID = parts[1]
	}
	if len(parts) == 3 {
		selection.kind, selection.limit = "events", 100
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalid
	}
	for key, vals := range query {
		if len(vals) != 1 || !selection.setParam(key, vals[0]) {
			return nil, invalid
		}
	}
	if selection.kind == "detail" && query.Has("snapshot_id") {
		return o.historicalDetail(now, query.Get("snapshot_id"), session, selection.filter.taskID)
	}
	if query.Has("cursor") {
		handle := query.Get("cursor")
		if !o.validHandle("cursor", handle) {
			return nil, observerInvalidCursor
		}
		cursor, live := o.cursors[handle]
		snap := o.snapshots[cursor.snapshot]
		if !live {
			snap = o.expiredCursors[handle]
		}
		if snap == nil {
			return nil, observerInvalidCursor
		}
		if snap.session != session || snap.scope != o.config.Scope {
			return nil, observerForbidden
		}
		if snap.selection != selection {
			return nil, observerInvalidCursor
		}
		if !live {
			return nil, observerExpired
		}
		return o.page(now, cursor.snapshot, snap, cursor.position)
	}
	if !o.reserve(session, selection.kind != "detail") {
		return nil, unavailable
	}
	defer o.release(session)
	generation := o.generation
	snap := &observerSnapshot{
		session: session, scope: o.config.Scope, selection: selection, at: now,
		source: "not_connected", rows: []json.RawMessage{}, next: make(map[int]string),
	}
	if o.config.ProductionConnected {
		snap.source = "connected"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var detail observerTask
	readErr := s.readObserverUnlocked(ctx, snap, &detail, observerMaxBytes-o.bytes)
	publishedAt := s.now().UTC()
	o.clean(publishedAt)
	if generation != o.generation || o.sessions[session].IsZero() {
		return nil, observerUnauthorized
	}
	if readErr != nil {
		return nil, readErr
	}
	if ctx.Err() != nil || !publishedAt.Before(now.Add(observerSnapshotTTL)) {
		return nil, unavailable
	}
	if selection.kind == "detail" {
		return observerDetail(publishedAt, snap.source, detail, nil, ""), nil
	}
	if o.bytes+snap.bytes > observerMaxBytes {
		return nil, unavailable
	}
	key := o.handle("snapshot")
	out, err := o.page(publishedAt, key, snap, 0)
	if err != nil {
		return nil, err
	}
	o.snapshots[key] = snap
	o.bytes += snap.bytes
	return out, nil
}

// The request owns its reservation until it returns, including across rotation.
func (s *Server) readObserverUnlocked(ctx context.Context, snap *observerSnapshot, detail *observerTask, budget int) error {
	s.observer.mu.Unlock()
	defer s.observer.mu.Lock()
	return s.readObserver(ctx, snap, detail, budget)
}

func (s *observerSelection) setParam(key, value string) bool {
	switch key {
	case "limit":
		if s.kind == "detail" || len(value) > 3 || !unsigned.MatchString(value) {
			return false
		}
		n, _ := strconv.Atoi(value)
		if n < 1 || n > 200 || (s.kind == "list" && n > 100) {
			return false
		}
		s.limit = n
	case "cursor":
		return s.kind != "detail"
	case "snapshot_id":
		return s.kind == "detail"
	case "task_id":
		if s.kind != "list" || !validObserverTaskID(value) {
			return false
		}
		s.filter.taskID = value
	case "execution_state":
		if s.kind != "list" || observerExecution(value) == nil {
			return false
		}
		s.filter.execution = value
	case "confirmation_state":
		if s.kind != "list" || observerConfirmation(value) == nil {
			return false
		}
		s.filter.confirmation = value
	default:
		return false
	}
	return true
}

func (o *observerState) historicalDetail(now time.Time, key, session, taskID string) (*observerEnvelope, error) {
	if !o.validHandle("snapshot", key) {
		return nil, observerInvalidCursor
	}
	snap, live := o.snapshots[key]
	if !live {
		snap = o.expiredSnapshots[key]
	}
	if snap == nil {
		return nil, observerInvalidCursor
	}
	if snap.session != session || snap.scope != o.config.Scope {
		return nil, observerForbidden
	}
	if snap.selection.kind != "list" {
		return nil, observerInvalidCursor
	}
	for i, id := range snap.taskIDs {
		if id == taskID {
			if !live {
				return nil, observerExpired
			}
			var row observerTask
			if err := json.Unmarshal(snap.rows[i], &row); err != nil {
				return nil, unavailable
			}
			return observerDetail(now, snap.source, row, &snap.at, key), nil
		}
	}
	return nil, notFound
}

func observerDetail(now time.Time, source string, detail observerTask, at *time.Time, key string) *observerEnvelope {
	return &observerEnvelope{
		Data: detail, ObservedAt: now, SnapshotAt: at, SnapshotID: key,
		SourceStatus: source, FieldStatus: observerDetailFields(detail),
	}
}

func (o *observerState) page(now time.Time, key string, snap *observerSnapshot, start int) (*observerEnvelope, error) {
	end := min(start+snap.selection.limit, len(snap.rows))
	out := observerEnvelope{
		Data: snap.rows[start:end], SnapshotAt: &snap.at, ObservedAt: now,
		SourceStatus: snap.source, FieldStatus: observerFields(),
	}
	if snap.selection.kind == "list" {
		out.SnapshotID = key
	} else {
		out.Watermark, out.Coverage = &snap.watermark, snap.coverage
		out.FieldStatus = map[string]string{}
		if len(snap.rows) == 0 {
			out.FieldStatus["events"] = "absent"
		}
	}
	if end < len(snap.rows) {
		next := snap.next[end]
		if next == "" {
			if !o.canIssueCursor(snap.session) {
				return nil, unavailable
			}
			next = o.handle("cursor")
			snap.next[end] = next
			o.cursors[next] = observerCursor{snapshot: key, position: end}
		}
		out.NextCursor = &next
	}
	return &out, nil
}

func (s *observerSnapshot) add(value any, budget int) error {
	raw := jsonBytes(value)
	// Charge row values plus slice/identifier storage and allocation overhead.
	cost := len(raw) + 256
	if len(s.rows) >= observerMaxRows || s.bytes+cost > budget {
		return unavailable
	}
	s.bytes += cost
	s.rows = append(s.rows, raw)
	return nil
}

func (s *Server) readObserver(ctx context.Context, snap *observerSnapshot, detail *observerTask, budget int) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	connected := snap.source == "connected"
	if snap.selection.kind == "list" {
		err = observerReadList(ctx, tx, snap, budget, connected)
	} else {
		var id, raw []byte
		id, raw, err = observerLookup(ctx, tx, snap.selection.filter.taskID, connected)
		if err == nil {
			if snap.selection.kind == "detail" {
				state, decodeErr := observerReadState(raw)
				if decodeErr != nil {
					return decodeErr
				}
				*detail = projectObserverTask(id, state)
			} else {
				err = observerReadEvents(snap, raw, budget)
			}
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

const observerListState = "CASE WHEN length(state) <= ? THEN state END"

func observerReadList(ctx context.Context, tx *sql.Tx, snap *observerSnapshot, budget int, connected bool) error {
	rows, err := tx.QueryContext(ctx, "SELECT id, "+observerListState+" FROM task WHERE source_kind='production' AND ? ORDER BY id", observerMaxState, connected)
	if err != nil {
		return err
	}
	defer rows.Close()
	filter := snap.selection.filter
	for rows.Next() {
		var id, raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		if filter.taskID != "" && observerTaskID(id) != filter.taskID {
			continue
		}
		state, err := observerReadState(raw)
		if err != nil {
			return err
		}
		task := projectObserverTask(id, state)
		if (filter.execution != "" && (task.Execution == nil || *task.Execution != filter.execution)) ||
			(filter.confirmation != "" && (task.Confirmation == nil || *task.Confirmation != filter.confirmation)) {
			continue
		}
		if err := snap.add(task, budget); err != nil {
			return err
		}
		snap.taskIDs = append(snap.taskIDs, task.TaskID)
	}
	return rows.Err()
}

func observerLookup(ctx context.Context, tx *sql.Tx, key string, connected bool) (id, raw []byte, err error) {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM task WHERE source_kind='production' AND ?", connected)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&id); err != nil {
			return nil, nil, err
		}
		if observerTaskID(id) == key {
			if err := rows.Close(); err != nil {
				return nil, nil, err
			}
			err = tx.QueryRowContext(ctx, "SELECT "+observerListState+" FROM task WHERE source_kind='production' AND id=?", observerMaxState, id).Scan(&raw)
			return id, raw, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return nil, nil, notFound
}

func observerReadState(raw []byte) (observerStoredState, error) {
	var state observerStoredState
	if err := json.Unmarshal(raw, &state); err != nil || state.View.LastEventSeq < 0 || state.View.LastEventSeq > maxSafe {
		return state, unavailable
	}
	return state, nil
}

func observerReadEvents(snap *observerSnapshot, raw []byte, budget int) error {
	var stored struct {
		observerStoredState
		Events []struct {
			Kind      string `json:"type"`
			MessageID string `json:"message_id"`
			Payload   struct {
				Seq       int64  `json:"event_seq"`
				Execution string `json:"execution_state"`
			} `json:"payload"`
		}
	}
	if err := json.Unmarshal(raw, &stored); err != nil || stored.View.LastEventSeq < 0 || stored.View.LastEventSeq > maxSafe {
		return unavailable
	}
	snap.watermark = stored.View.LastEventSeq
	snap.coverage = &observerCoverage{Kind: "persisted_status_result"}
	sort.SliceStable(stored.Events, func(i, j int) bool {
		return stored.Events[i].Payload.Seq < stored.Events[j].Payload.Seq
	})
	var last int64
	for _, event := range stored.Events {
		seq := event.Payload.Seq
		if (event.Kind != "status" && event.Kind != "result") || seq <= 0 || seq > snap.watermark {
			continue
		}
		if seq <= last {
			return unavailable
		}
		if seq != last+1 {
			snap.coverage.Missing = true
		}
		if snap.coverage.First == nil {
			snap.coverage.First = &seq
		}
		snap.coverage.Last = &seq
		last = seq
		if err := snap.add(observerEvent{
			Seq: seq, Kind: event.Kind, Execution: observerExecution(event.Payload.Execution),
			MessageHash: observerCorrelation(event.MessageID),
		}, budget); err != nil {
			return err
		}
	}
	snap.coverage.Missing = snap.coverage.Missing || last != snap.watermark
	return nil
}
