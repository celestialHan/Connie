package inbox

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
)

// ReceiveEvents persists one live batch. A gap must be reconciled before the next push.
func (d *service) ReceiveEvents(ctx context.Context, batch model.EventBatch) error {
	started := time.Now()
	if err := d.acceptPush(batch); err != nil {
		return err
	}
	return d.submitPending(ctx, started, nil)
}

// SyncEvents submits a complete inventory only after all pages are durable.
func (d *service) SyncEvents(ctx context.Context) error {
	started := time.Now()
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return err
	}
	return d.submitPending(ctx, started, snapshot)
}

func (d *service) RetryPendingEvents(ctx context.Context) error {
	return d.submitPending(ctx, time.Now(), nil)
}

func (d *service) submitPending(ctx context.Context, started time.Time, snapshot *team.ExecutionSnapshot) error {
	groups, err := d.batches()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	events := team.Events{Started: started, Projects: groups, Snapshot: snapshot, Inbox: d.callbacks()}
	return d.HandleInboxEvents(ctx, events)
}

func (d *service) callbacks() team.Inbox {
	return team.Inbox{Deliver: d.deliverEvent, Unconfirmed: d.unconfirmed, Remind: d.remind, Retry: d.Retry}
}

func (d *service) remind(ctx context.Context, events []model.Event, access team.ReminderAccess) {
	if d.Runtime == nil {
		return
	}
	pending := make(notices)
	for _, w := range events {
		key := membership{w.Space, w.InboxWorker, w.InboxEpoch}
		pending[key] = append(pending[key], w)
	}
	d.schedule(ctx, pending, access)
}

// GetCheckpoint supplies the last committed cursor for the WebSocket handshake.
func (d *service) GetCheckpoint() (int64, error) {
	scan, err := d.Store.Scan()
	return scan.Checkpoint, err
}

func (d *service) loadScan() (store.Scan, error) {
	scan, err := d.Store.Scan()
	if err != nil {
		return store.Scan{}, err
	}
	identity, _ := json.Marshal([]string{d.Client.ID, d.Client.ID})
	legacyIdentity, _ := json.Marshal([]string{d.Client.HTTP.Origin(), d.Client.ID})
	if len(scan.Identity) > 0 && string(scan.Identity) != string(identity) && string(scan.Identity) != string(legacyIdentity) ||
		scan.Origin != "" && scan.Origin != d.Client.HTTP.Origin() {
		return store.Scan{}, errors.New("local store belongs to another daemon or server")
	}
	scan.Identity, scan.Origin = identity, d.Client.HTTP.Origin()
	return scan, nil
}

// The global cursor can skip other devices' events. Check the sender's lower
// bound, not consecutive event IDs. Never use a push to infer missing claims.
func (d *service) acceptPush(p model.EventBatch) error {
	scan, err := d.loadScan()
	if err != nil {
		return err
	}
	if p.After == nil || *p.After != scan.Checkpoint || p.Checkpoint < scan.Checkpoint || p.Epoch == "" || p.Epoch != scan.Epoch ||
		p.Items == nil || p.More || p.Next != "" || scan.PendingEpoch != "" || scan.Page != "" {
		return errors.New("event stream requires reconciliation")
	}
	items := make([]store.Record, 0, len(p.Items))
	for _, raw := range p.Items {
		var item model.Event
		if json.Unmarshal(raw, &item) != nil || item.Kind == "" || item.Detail != "" || item.Cursor <= 0 || item.Cursor > p.Checkpoint {
			return errors.New("invalid pushed event")
		}
		record, err := d.record(&item, raw, false)
		if err != nil {
			return err
		}
		// Delivered notices are replaced by a per-member reminder. Replaying
		// an old notice ID would otherwise trigger another summary request.
		if item.Kind == team.CooperativeNotice && item.Cursor <= scan.Checkpoint {
			continue
		}
		items = append(items, record)
	}
	scan.Checkpoint = p.Checkpoint
	return d.Store.SavePage(scan, items, nil)
}

func (d *service) record(item *model.Event, raw json.RawMessage, claim bool) (store.Record, error) {
	id := item.ID
	if claim {
		id = item.Claim
	}
	if id == "" || item.Daemon != d.Client.ID || item.Space == "" {
		return store.Record{}, errors.New("invalid event identity")
	}
	if item.Kind == team.CooperativeNotice && (claim || item.Cursor <= 0 || item.InboxEpoch < 1 || item.InboxWorker == "" ||
		id != "inbox_"+strconv.FormatInt(item.Cursor, 10)) {
		return store.Record{}, errors.New("invalid cooperative inbox notice")
	}
	return store.Record{ID: id, JSON: raw}, nil
}

const pageLimit = 256 * 1024

// A snapshot belongs to one HTTP reconciliation.
// Partial pages are durable, but only the final page advances the checkpoint.
type snapshot struct {
	scan      store.Scan
	cursor    string
	seen      map[string]bool
	inventory team.ExecutionSnapshot
}

func (d *service) readSnapshot(ctx context.Context) (*team.ExecutionSnapshot, error) {
	scan, err := d.loadScan()
	if err != nil {
		return nil, err
	}
	s := &snapshot{scan: scan, seen: make(map[string]bool)}
	for ctx.Err() == nil {
		page, err := d.fetchPage(ctx, s)
		if err != nil {
			return nil, err
		}
		if err := d.acceptPage(ctx, s, page); err != nil {
			return nil, err
		}
		if page.Complete {
			return &s.inventory, nil
		}
	}
	return nil, ctx.Err()
}

func (d *service) fetchPage(ctx context.Context, s *snapshot) (model.EventBatch, error) {
	var page model.EventBatch
	query := "?after=" + strconv.FormatInt(s.scan.Checkpoint, 10)
	if s.cursor != "" {
		query = "?cursor=" + url.QueryEscape(s.cursor)
	}
	err := d.Client.Request(ctx, http.MethodGet, d.Client.Path()+"/work"+query, nil, pageLimit, &page)
	return page, err
}

func (d *service) acceptPage(ctx context.Context, s *snapshot, p model.EventBatch) error {
	scan := &s.scan
	if p.Epoch == "" || s.inventory.Epoch != "" && p.Epoch != s.inventory.Epoch || p.Items == nil || p.Claims == nil ||
		p.Checkpoint < scan.Checkpoint || p.Cursor != p.Checkpoint || p.More == p.Complete ||
		p.More && (p.Next == "" || s.seen[p.Next] || p.Checkpoint != scan.Checkpoint) || p.Complete && p.Next != "" {
		return errors.New("invalid event page")
	}
	s.inventory.Epoch = p.Epoch
	d.ObserveEpoch(p.Epoch)
	items, err := d.expand(ctx, s, p.Items, false)
	if err != nil {
		return err
	}
	claims, err := d.expand(ctx, s, p.Claims, true)
	if err != nil {
		return err
	}
	scan.Page, scan.PendingEpoch = p.Next, p.Epoch
	if p.Complete {
		if p.CooperativeNotices && !scan.CooperativeNotices && scan.Checkpoint > 0 {
			legacy, err := catchUpNotices(d.Store, d.Client.ID)
			if err != nil {
				return err
			}
			items = append(items, legacy...)
		}
		scan.CooperativeNotices = p.CooperativeNotices
		scan.Checkpoint, scan.Epoch, scan.PendingEpoch = p.Checkpoint, p.Epoch, ""
	}
	if err := d.Store.SavePage(*scan, items, claims); err != nil {
		return err
	}
	s.cursor = p.Next
	s.seen[p.Next] = true
	return nil
}

func (d *service) expand(ctx context.Context, s *snapshot, entries []json.RawMessage, claim bool) ([]store.Record, error) {
	result := make([]store.Record, 0, len(entries))
	for _, raw := range entries {
		var item model.Event
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		if item.Detail != "" {
			data, err := d.detail(ctx, item.Detail, s.inventory.Epoch)
			if err != nil {
				return nil, err
			}
			var expanded model.Event
			if json.Unmarshal(data, &expanded) != nil || expanded.ID != item.ID && item.ID != "" ||
				expanded.Claim != item.Claim && item.Claim != "" {
				return nil, errors.New("event detail identity mismatch")
			}
			raw, item = data, expanded
		}
		record, err := d.record(&item, raw, claim)
		if err != nil {
			return nil, err
		}
		if claim {
			s.inventory.Claims = append(s.inventory.Claims, item)
		}
		result = append(result, record)
	}
	return result, nil
}

func (d *service) detail(ctx context.Context, cursor, epoch string) ([]byte, error) {
	var data []byte
	var size int
	var digest string
	for cursor != "" {
		var p struct {
			Chunk, Digest string
			Length        int
			Epoch         string `json:"server_epoch"`
			Next          string `json:"next_page_cursor"`
		}
		if err := d.Client.Request(ctx, http.MethodGet, d.Client.Path()+"/work?cursor="+url.QueryEscape(cursor), nil, pageLimit, &p); err != nil {
			return nil, err
		}
		if p.Epoch != epoch || p.Length < 1 || p.Length > auth.DetailLimit || p.Next == cursor {
			return nil, errors.New("invalid event detail page")
		}
		if size == 0 {
			size, digest = p.Length, p.Digest
		}
		chunk, err := base64.StdEncoding.Strict().DecodeString(p.Chunk)
		if err != nil || len(chunk) == 0 || size != p.Length || digest != p.Digest || len(data)+len(chunk) > size {
			return nil, errors.New("invalid event detail chunk")
		}
		data = append(data, chunk...)
		cursor = p.Next
	}
	sum := sha256.Sum256(data)
	if len(data) != size || hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("invalid event detail digest")
	}
	return data, nil
}

// catchUpNotices seeds one notice per attached membership when upgrading
// from a checkpoint that predates cooperative inbox notifications.
func catchUpNotices(db *store.Store, daemonID string) ([]store.Record, error) {
	rows, err := db.Rows(store.Sessions)
	if err != nil {
		return nil, err
	}
	var notices []store.Record
	for _, row := range rows {
		if !strings.HasPrefix(row.ID, "cooperative:") {
			continue
		}
		var member model.Worker
		if err := json.Unmarshal(row.JSON, &member); err != nil {
			return nil, err
		}
		if member.State != "attached" || member.Space == "" || member.ID == "" || member.Epoch < 1 {
			continue
		}
		id := "catchup_" + member.ID
		raw, err := json.Marshal(map[string]any{"kind": team.CooperativeNotice, "work_id": id, "daemon_id": daemonID,
			"space_id": member.Space, "inbox_worker_id": member.ID, "membership_epoch": member.Epoch})
		if err != nil {
			return nil, err
		}
		notices = append(notices, store.Record{ID: id, JSON: raw})
	}
	return notices, nil
}

func (s *service) batches() (map[string][]team.Entry, error) {
	groups := make(map[string][]team.Entry)
	rows, err := s.Store.PendingInbox()
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		var w model.Event
		if err := json.Unmarshal(row.JSON, &w); err != nil {
			return nil, err
		}
		if w.Daemon != s.Client.ID || w.ID != row.ID {
			continue
		}
		groups[w.Space] = append(groups[w.Space], team.Entry{Event: w, Record: row})
	}
	return groups, nil
}
