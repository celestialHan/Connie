package daemon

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

	"connie/internal/local/localstore"
)

const pageLimit = 256 * 1024

const detailLimit = 4 * 1024 * 1024

type workPage struct {
	Items, Claims []json.RawMessage
	Epoch         string `json:"server_epoch"`
	Next          string `json:"next_page_cursor"`
	More          bool   `json:"has_more"`
	Complete      bool   `json:"scan_complete"`
	Cursor        int64  `json:"next_cursor"`
	Checkpoint    int64  `json:"checkpoint_after"`
}

type messageImage struct {
	ID        string `json:"image_id"`
	MediaType string `json:"media_type"`
	Size      int    `json:"size"`
	Hash      string `json:"hash"`
}

type work struct {
	Images       []messageImage  `json:"images,omitempty"`
	Scope        json.RawMessage `json:"scope"`
	TaskData     taskData        `json:"task"`
	Worker       string          `json:"worker_id"`
	CWD          string          `json:"cwd"`
	Role         string          `json:"role"`
	Tool         string          `json:"tool"`
	Reason       string          `json:"reason"`
	Expiry       int64           `json:"expires_at"`
	LaunchState  string          `json:"launch_state"`
	Ticket       string          `json:"approval_ticket"`
	Binding      string          `json:"binding_hash"`
	ID           string          `json:"work_id"`
	Daemon       string          `json:"daemon_id"`
	Claim        string          `json:"claim_id"`
	Space        string          `json:"space_id"`
	Session      string          `json:"session_id"`
	Task         string          `json:"task_id"`
	Spawn        string          `json:"spawn_id"`
	Launch       string          `json:"launch_id"`
	Kind         string          `json:"kind"`
	State        string          `json:"state"`
	Detail       string          `json:"detail_cursor"`
	Delivery     string          `json:"delivery_state"`
	SenderRole   string          `json:"sender_role,omitempty"`
	Reference    string          `json:"item_id,omitempty"`
	ReplyID      string          `json:"reply_id,omitempty"`
	MessageID    string          `json:"message_id"`
	SourceItem   string          `json:"source_item_id"`
	TargetRole   string          `json:"target_role"`
	Notification bool            `json:"notification_only"`
	Approval     string          `json:"approval_id"`
	Rewake       bool            `json:"requires_rewake"`
	LastSeq      int64           `json:"last_seq"`
	Text         string          `json:"text"`
	Origin       json.RawMessage `json:"origin"`
	ReplyTo      json.RawMessage `json:"reply_to"`
	Instruction  string          `json:"instruction"`

	InboxWorker string `json:"inbox_worker_id"`
	InboxEpoch  int64  `json:"membership_epoch"`
}

func (d *Daemon) scan(ctx context.Context, scan localstore.Scan) ([]localstore.Record, error) {
	// Restart from the complete checkpoint. Durable inbox rows deduplicate the
	// already-read prefix, and server-owned page tokens can expire on restart.
	cursor, epoch := "", ""
	seen := map[string]bool{}
	var claims []localstore.Record
	identity, _ := json.Marshal([]string{d.ID, d.ID})
	legacyIdentity, _ := json.Marshal([]string{d.HTTP.Origin(), d.ID})
	if len(scan.Identity) > 0 && string(scan.Identity) != string(identity) && string(scan.Identity) != string(legacyIdentity) ||
		scan.Origin != "" && scan.Origin != d.HTTP.Origin() {
		return nil, errors.New("local store belongs to another daemon or server")
	}
	scan.Identity, scan.Origin = identity, d.HTTP.Origin()
	for {
		var p workPage
		query := "?after=" + strconv.FormatInt(scan.Checkpoint, 10)
		if cursor != "" {
			query = "?cursor=" + url.QueryEscape(cursor)
		}
		if err := d.request(ctx, http.MethodGet, d.path()+"/work"+query, nil, pageLimit, &p); err != nil {
			return nil, err
		}
		if p.Epoch == "" || epoch != "" && p.Epoch != epoch || p.Items == nil || p.Claims == nil ||
			p.Checkpoint < scan.Checkpoint || p.Cursor != p.Checkpoint || p.More == p.Complete ||
			p.More && (p.Next == "" || seen[p.Next] || p.Checkpoint != scan.Checkpoint) || p.Complete && p.Next != "" {
			return nil, errors.New("invalid work page")
		}
		epoch = p.Epoch
		if epoch != d.epoch {
			d.credentialsMu.Lock()
			d.credentials = make(map[string]credential)
			d.credentialsMu.Unlock()
			if runtime, ok := d.Host.(interface{ InvalidateCredentials() }); ok {
				runtime.InvalidateCredentials()
			}
			d.epoch = epoch
		}
		items, err := d.expand(ctx, p.Items, epoch, false)
		if err != nil {
			return nil, err
		}
		batch, err := d.expand(ctx, p.Claims, epoch, true)
		if err != nil {
			return nil, err
		}
		claims = append(claims, batch...)
		scan.Page, scan.PendingEpoch = p.Next, epoch
		if p.Complete {
			scan.Checkpoint, scan.Epoch, scan.PendingEpoch = p.Checkpoint, epoch, ""
		}
		if err := d.Store.SavePage(scan, items, batch); err != nil {
			return nil, err
		}
		if p.Complete {
			return claims, nil
		}
		cursor = p.Next
		seen[cursor] = true
	}
}

func (d *Daemon) expand(ctx context.Context, entries []json.RawMessage, epoch string, claim bool) ([]localstore.Record, error) {
	result := make([]localstore.Record, 0, len(entries))
	for _, raw := range entries {
		var item work
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		if item.Detail != "" {
			data, err := d.detail(ctx, item.Detail, epoch)
			if err != nil {
				return nil, err
			}
			var expanded work
			if json.Unmarshal(data, &expanded) != nil || expanded.ID != item.ID && item.ID != "" ||
				expanded.Claim != item.Claim && item.Claim != "" {
				return nil, errors.New("work detail identity mismatch")
			}
			raw, item = data, expanded
		}
		id := item.ID
		if claim {
			id = item.Claim
		}
		if id == "" || item.Daemon != d.ID || item.Space == "" {
			return nil, errors.New("invalid work identity")
		}
		result = append(result, localstore.Record{ID: id, JSON: raw})
	}
	return result, nil
}

func (d *Daemon) detail(ctx context.Context, cursor, epoch string) ([]byte, error) {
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
		if err := d.request(ctx, http.MethodGet, d.path()+"/work?cursor="+url.QueryEscape(cursor), nil, pageLimit, &p); err != nil {
			return nil, err
		}
		if p.Epoch != epoch || p.Length < 1 || p.Length > detailLimit || p.Next == cursor {
			return nil, errors.New("invalid work detail page")
		}
		if size == 0 {
			size, digest = p.Length, p.Digest
		}
		chunk, err := base64.StdEncoding.Strict().DecodeString(p.Chunk)
		if err != nil || len(chunk) == 0 || size != p.Length || digest != p.Digest || len(data)+len(chunk) > size {
			return nil, errors.New("invalid work detail chunk")
		}
		data = append(data, chunk...)
		cursor = p.Next
	}
	sum := sha256.Sum256(data)
	if len(data) != size || hex.EncodeToString(sum[:]) != digest {
		return nil, errors.New("invalid work detail digest")
	}
	return data, nil
}
