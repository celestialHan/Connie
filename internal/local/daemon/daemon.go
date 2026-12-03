// Package daemon runs the local collaboration journal and work loop.
package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/local/localstore"
)

const pageLimit = 256 * 1024
const detailLimit = 4 * 1024 * 1024

type object = map[string]any

type Daemon struct {
	Instance        string
	Workspace       string
	Store           *localstore.Store
	Host            host.Host
	HTTP            *collabclient.HTTP
	ID, Token, Mode string
	mu              sync.Mutex
	ready           atomic.Bool
	epoch           string
	credentialsMu   sync.Mutex
	credentials     map[string]credential
	routerRetryAt   map[string]time.Time
	workerRetryAt   map[string]time.Time
	taskRecoveryAt  map[string]time.Time
	codexHome       string
}

type credential struct {
	Token   string `json:"token"`
	Expires int64  `json:"expires_at"`
	Epoch   string `json:"server_epoch,omitempty"`
}

func (d *Daemon) request(ctx context.Context, method, path string, body any, limit int, out any) error {
	raw, err := d.HTTP.Request(ctx, method, path, d.Token, body, limit)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (d *Daemon) post(ctx context.Context, path, id string, body object, out any) error {
	body["request_id"] = id
	return d.request(ctx, http.MethodPost, path, body, detailLimit, out)
}
func (d *Daemon) path() string { return collabclient.Route("daemons", d.ID) }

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

type row struct {
	Turn          string `json:"turn_id,omitempty"`
	Worker        string `json:"worker_id,omitempty"`
	Kind          string `json:"kind,omitempty"`
	InterruptSent bool   `json:"interrupt_sent,omitempty"`
	Cancel        bool   `json:"cancel_requested,omitempty"`
	host.Spec
	ID                string `json:"id"`
	Space             string `json:"space_id"`
	State             string `json:"state"`
	Seq               int64  `json:"seq"`
	ControllerGrant   string `json:"controller_grant,omitempty"`
	CredentialPending bool   `json:"credential_pending,omitempty"`
	NativeThread      string `json:"native_thread_id,omitempty"`
}

type outgoing struct {
	ID       string                     `json:"id"`
	Claim    string                     `json:"claim_id,omitempty"`
	Work     string                     `json:"work_id,omitempty"`
	Payload  map[string]json.RawMessage `json:"payload"`
	State    string                     `json:"state,omitempty"`
	Attempts int                        `json:"attempts,omitempty"`
	Next     int64                      `json:"next_attempt_at,omitempty"`
}

func (d *Daemon) Cycle(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if runtime, ok := d.Host.(interface{ RetryRouterReplies() }); ok {
		runtime.RetryRouterReplies()
	}
	if !d.ready.Load() {
		c := d.Host.Probe()
		caps := object{"ws_wakeup": false, "http_fallback": true, "resume": c.Resume,
			"orphan_reconcile": c.Resume || c.Exclusive, "visible_spawn": c.Visible, "background_spawn": c.BackgroundSpawn,
			"bind_existing":   c.BindExisting,
			"steer_supported": c.Steer, "exclusive_turn": c.Exclusive, "input_busy": c.InputBusy,
			"tools": []string{"codex"}, "host_mode": d.Mode}
		if err := d.post(ctx, d.path()+"/capabilities", identity.ID(), object{"capabilities": caps}, nil); err != nil {
			return err
		}
	}
	scan, err := d.Store.Scan()
	if err != nil {
		return err
	}
	claims, err := d.scan(ctx, scan)
	if err != nil {
		return err
	}
	if err = d.recover(ctx, claims); err != nil {
		return err
	}
	if err = d.flush(ctx); err != nil {
		return err
	}
	if err = d.completeTasks(ctx); err != nil {
		return err
	}
	if err = d.flushRouterReplies(ctx); err != nil {
		return err
	}
	if err = d.refreshPending(ctx); err != nil {
		return err
	}
	if err = d.process(ctx); err != nil {
		return err
	}
	if err = d.flush(ctx); err != nil {
		return err
	}
	d.ready.Store(true)
	return nil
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

func (d *Daemon) flush(ctx context.Context) error {
	for range 24 {
		rows, err := d.Store.ReadyOutbox(time.Now())
		if err != nil || len(rows) == 0 {
			return err
		}
		record := rows[0]
		var msg outgoing
		if err := json.Unmarshal(record.JSON, &msg); err != nil {
			return err
		}
		path := d.path() + "/receipts"
		if msg.Claim != "" {
			path = collabclient.Route("claims", msg.Claim, "events")
		}
		body := make(object, len(msg.Payload))
		for key, value := range msg.Payload {
			body[key] = value
		}
		var ack struct {
			Last int64  `json:"last_seq"`
			Work string `json:"work_id"`
		}
		sendErr := d.post(ctx, path, record.ID, body, &ack)
		if sendErr == nil {
			var seq int64
			_ = json.Unmarshal(msg.Payload["seq"], &seq)
			if msg.Claim != "" && (seq <= 0 || ack.Last < seq) || msg.Claim == "" && ack.Work != msg.Work {
				sendErr = errors.New("unconfirmed outbox ACK")
			}
		}
		if sendErr == nil {
			err = d.Store.Transaction(func(t *localstore.Tx) error {
				if err := t.Save(localstore.Events, record.ID, object{"claim_id": msg.Claim, "work_id": msg.Work, "last_seq": ack.Last}); err != nil {
					return err
				}
				return t.Remove(localstore.Outbox, record.ID)
			})
		} else {
			msg.Attempts++
			msg.State = "retry"
			delay := min(500*time.Millisecond*(1<<min(msg.Attempts, 6)), 30*time.Second)
			var fault *collabclient.HTTPError
			if errors.As(sendErr, &fault) {
				delay = max(delay, fault.RetryAfter)
				if slices.Contains([]int{400, 403, 404, 410, 413, 422}, fault.Status) ||
					fault.Status == 409 && fault.Code != "not_ready" && fault.Code != "sequence_gap" {
					msg.State = "quarantined"
				}
			}
			msg.Next = time.Now().Add(delay).UnixMilli()
			err = d.Store.Transaction(func(t *localstore.Tx) error {
				if err := t.Save(localstore.Outbox, record.ID, msg); err != nil {
					return err
				}
				return t.Save(localstore.Diagnostics, "delivery:"+digest([]byte(record.ID)), object{
					"stage": msg.State, "attempts": msg.Attempts, "next_attempt_at": msg.Next,
				})
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *Daemon) persist(table localstore.Table, r row) error {
	return d.Store.Transaction(func(t *localstore.Tx) error {
		if table == localstore.Router && r.State != "completed" {
			var current row
			_, err := t.Get(table, r.ID, &current)
			if err != nil || current.Claim == r.Claim && current.State == "completed" {
				return err
			}
		}
		return t.Save(table, r.ID, r)
	})
}
func (d *Daemon) get(table localstore.Table, id string) (r row, found bool, err error) {
	err = d.Store.Transaction(func(t *localstore.Tx) error { var e error; found, e = t.Get(table, id, &r); return e })
	return
}
func (d *Daemon) stage(table localstore.Table, r row, kind string, evidence object) error {
	return d.Store.Transaction(func(t *localstore.Tx) error {
		var current row
		exists, err := t.Get(table, r.ID, &current)
		if err != nil {
			return err
		}
		if exists && current.Claim == r.Claim {
			if table == localstore.Router && current.State == "completed" {
				return nil
			}
			r.Seq = max(r.Seq, current.Seq)
		}
		r.Seq++
		id := r.Claim + ":" + strconv.FormatInt(r.Seq, 10)
		if err := t.Save(table, r.ID, r); err != nil {
			return err
		}
		return t.Save(localstore.Outbox, id, object{"id": id, "claim_id": r.Claim,
			"payload": object{"seq": r.Seq, "kind": kind, "evidence": evidence}})
	})
}

func (d *Daemon) recover(ctx context.Context, claims []localstore.Record) error {
	grant := digest([]byte(d.Token))
	// Task observations must precede Router observations for the same space.
	slices.SortStableFunc(claims, func(a, b localstore.Record) int {
		var first, second work
		_ = json.Unmarshal(a.JSON, &first)
		_ = json.Unmarshal(b.JSON, &second)
		if first.Kind == second.Kind {
			return 0
		}
		if first.Kind == "wake" {
			return 1
		}
		if second.Kind == "wake" {
			return -1
		}
		return 0
	})
	observed := map[localstore.Table]map[string]bool{
		localstore.Router: {}, localstore.Queue: {}, localstore.Launch: {},
	}
	for _, record := range claims {
		var w work
		if err := json.Unmarshal(record.JSON, &w); err != nil {
			return err
		}
		table, id := localstore.Router, w.Space
		switch w.Kind {
		case "task":
			table, id = localstore.Queue, w.Task
		case "spawn":
			table, id = localstore.Launch, w.Spawn
		case "wake":
		default:
			continue
		}
		if id == "" {
			return errors.New("claim missing recovery identity")
		}
		observed[table][id] = true
		r, found, err := d.get(table, id)
		if err != nil {
			return err
		}
		if found && (r.Claim != w.Claim && r.Work != w.ID || slices.Contains([]string{"completed", "failed", "skipped", "succeeded", "cancelled"}, r.State)) {
			continue
		}
		if !found {
			r = row{ID: id, Space: w.Space, Spec: host.Spec{Claim: w.Claim, Work: w.ID, Session: w.Session, Task: w.Task, Launch: w.Launch}}
		}
		if table == localstore.Queue {
			r.restoreUnconfirmedClaim()
		}
		if r.Work == w.ID && r.Claim == "" {
			r.Claim = w.Claim
		}
		sameController := r.ControllerGrant == grant
		if table == localstore.Router && !sameController {
			r.ControllerGrant = grant
			if err := d.persist(table, r); err != nil {
				return err
			}
		}
		r.Seq = max(r.Seq, w.LastSeq)
		r.Spec.Space = r.Space
		if w.Kind == "task" && r.State == "claiming" {
			if r.Work != w.ID || r.Claim != w.Claim || r.Session != w.Session {
				return host.ErrBinding
			}
			if err := d.recoverUnstartedTask(ctx, r, w); err != nil {
				return err
			}
			continue
		}
		proof, err := d.Host.Reconcile(ctx, r.Spec)
		if errors.Is(err, host.ErrUnavailable) && w.Kind == "wake" && w.State == "unknown" &&
			!w.Rewake && found && sameController && r.Claim == w.Claim && r.Session != "" && r.Session == w.Session {
			proof, err = d.resumeRouter(ctx, r)
		}
		if err == nil && w.Kind == "wake" && proof.Verified && proof.Owned && proof.State == "stopped" &&
			proof.Claim == r.Claim && r.Session != "" && proof.Session == r.Session {
			r.State, r.CredentialPending = "completed", false
			if err = d.stage(table, r, "stopped", object{"claim_id": r.Claim, "session_id": r.Session, "verified": true}); err != nil {
				return err
			}
			continue
		}
		if err == nil && w.Kind == "task" && slices.Contains([]string{"succeeded", "failed", "cancelled"}, proof.State) {
			continue
		}
		if err == nil && proof.Verified && proof.Owned && proof.Claim == w.Claim && proof.Session != "" &&
			(w.Session == "" || proof.Session == w.Session) && proof.State == "running" {
			if w.Kind == "spawn" || w.State != "unknown" || w.Rewake || r.CredentialPending {
				continue
			}
			r.State, r.Session, r.CredentialPending = "running", proof.Session, true
			if w.Kind == "wake" && proof.Thread != "" {
				r.NativeThread = proof.Thread
			}
			evidence := object{"claim_id": r.Claim, "session_id": r.Session, "state": "running", "verified": true, "server_epoch": d.epoch}
			if w.Kind == "task" {
				r.Turn = proof.Turn
				evidence["task_id"], evidence["turn_id"] = r.Task, proof.Turn
			}
			if err = d.stage(table, r, "reconcile", evidence); err != nil {
				return err
			}
			continue
		}
		if r.State == "stopped" || r.State == "unknown" || !found && w.State == "unknown" {
			if !found {
				r.State = "unknown"
				if err = d.persist(table, r); err != nil {
					return err
				}
			}
			continue
		}
		r.State = "unknown"
		evidence := object{}
		if w.Kind == "task" {
			evidence = object{"claim_id": r.Claim, "session_id": r.Session, "task_id": r.Task}
		}
		if w.Kind == "spawn" {
			if r.Launch == "" {
				if err = d.persist(table, r); err != nil {
					return err
				}
				continue
			}
			evidence["launch_id"] = r.Launch
		}
		if w.State == "unknown" {
			err = d.persist(table, r)
		} else {
			err = d.stage(table, r, "unknown", evidence)
		}
		if err != nil {
			return err
		}
	}
	for table, seen := range observed {
		records, err := d.Store.Rows(table)
		if err != nil {
			return err
		}
		for _, record := range records {
			if seen[record.ID] {
				continue
			}
			var r row
			if err := json.Unmarshal(record.JSON, &r); err != nil {
				return err
			}
			if table == localstore.Router && r.Claim != "" && r.State != "completed" {
				// The work scan is filtered by the controller grant and its scope.
				if r.ControllerGrant == grant {
					if err = d.finishRouter(r.Space, r.Claim, r.Session); err != nil {
						return err
					}
				}
				continue
			}
			if table == localstore.Queue {
				r.restoreUnconfirmedClaim()
			}
			if table == localstore.Queue && r.State == "claiming" {
				if err := d.releaseUnstartedTask(r.Spec); err != nil {
					return err
				}
				if r.Claim != "" {
					r.State = "completed"
				}
				if err := d.persist(table, r); err != nil {
					return err
				}
				continue
			}
			if !slices.Contains([]string{"claiming", "consuming", "starting", "running"}, r.State) {
				continue
			}
			if r.Claim != "" {
				proof, err := d.Host.Reconcile(ctx, r.Spec)
				if err == nil && proof.Verified && proof.Owned && proof.Claim == r.Claim && proof.Session == r.Session {
					continue
				}
			}
			r.State = "unknown"
			if err = d.persist(table, r); err != nil {
				return err
			}
		}
	}

	return nil
}

func (d *Daemon) resumeRouter(ctx context.Context, r row) (host.Evidence, error) {
	runtime, ok := d.Host.(interface {
		ResumeRouter(ctx context.Context, spec host.Spec, thread string) (host.Evidence, error)
	})
	if !ok || time.Now().Before(d.routerRetryAt[r.Claim]) {
		return host.Evidence{}, host.ErrUnavailable
	}
	if d.routerRetryAt == nil {
		d.routerRetryAt = make(map[string]time.Time)
	}
	d.routerRetryAt[r.Claim] = time.Now().Add(10 * time.Second)
	deadline, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	token, err := d.role(deadline, object{"role": "router", "space_id": r.Space, "claim_id": r.Claim, "router_recovery": true})
	if err != nil {
		return host.Evidence{}, err
	}
	r.Spec.Credential = token
	proof, err := runtime.ResumeRouter(deadline, r.Spec, r.NativeThread)
	if err == nil {
		delete(d.routerRetryAt, r.Claim)
	}
	return proof, err
}

func (d *Daemon) role(ctx context.Context, fields object) (string, error) {
	c, err := d.roleCredential(ctx, fields, false)
	return c.Token, err
}

func (d *Daemon) roleCredential(ctx context.Context, fields object, refresh bool) (credential, error) {
	d.credentialsMu.Lock()
	defer d.credentialsMu.Unlock()
	key, _ := json.Marshal(fields)
	existing := d.credentials[string(key)]
	if !refresh && existing.Expires > time.Now().Add(time.Minute).UnixMilli() {
		return existing, nil
	}
	delete(d.credentials, string(key))
	// A forced renewal can reach the current server before the work scan sees its epoch.
	var c credential
	if err := d.post(ctx, collabclient.Route("tokens"), identity.ID(), maps.Clone(fields), &c); err != nil {
		return credential{}, err
	}
	if c.Token == "" || c.Token == d.Token || c.Expires <= time.Now().UnixMilli() ||
		fields["attach_mode"] == "cooperative" && c.Epoch == "" {
		return credential{}, errors.New("invalid role credential")
	}
	if d.credentials == nil {
		d.credentials = make(map[string]credential)
	}
	d.credentials[string(key)] = c
	return c, nil
}

func (d *Daemon) refreshPending(ctx context.Context) error {
	for _, table := range []localstore.Table{localstore.Router, localstore.Queue} {
		records, err := d.Store.Rows(table)
		if err != nil {
			return err
		}
		for _, record := range records {
			var r row
			if err := json.Unmarshal(record.JSON, &r); err != nil {
				return err
			}
			r.Spec.Space = r.Space
			if r.State != "running" {
				continue
			}
			proof, observeErr := d.Host.Reconcile(ctx, r.Spec)
			if observeErr != nil || !proof.Verified || proof.State != "running" {
				continue
			}
			fields := object{"role": "router", "space_id": r.Space, "claim_id": r.Claim}
			if table == localstore.Queue {
				fields["role"], fields["task_id"], fields["session_id"], fields["cwd"] = "worker", r.Task, r.Session, r.CWD
				h, ok := d.Host.(interface {
					ProofHash(spec host.Spec) (string, error)
				})
				if !ok {
					continue
				}
				hash, err := h.ProofHash(r.Spec)
				if err != nil {
					continue
				}
				fields["attach_proof_hash"] = hash
			}
			token, err := d.role(ctx, fields)
			if err != nil {
				continue
			}
			if err = d.Host.Refresh(ctx, r.Spec, token); err != nil {
				continue
			}
			if !r.CredentialPending {
				continue
			}
			r.CredentialPending = false
			if err = d.persist(table, r); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *Daemon) process(ctx context.Context) error {
	rows, err := d.Store.Rows(localstore.Inbox)
	if err != nil {
		return err
	}
	for _, record := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var w work
		if err := json.Unmarshal(record.JSON, &w); err != nil {
			return err
		}
		if w.Daemon != d.ID || w.ID != record.ID {
			continue
		}
		if w.Delivery == "dispatching" {
			if err = d.receipt(w, "unknown", object{"delivery_reason": "host_unconfirmed"}); err != nil {
				return err
			}
			continue
		}
		if w.Delivery != "" && w.Delivery != "queued" {
			continue
		}
		switch {
		case w.Kind == "spawn":
			err = d.spawn(ctx, w)
		case w.Kind == "task":
			err = d.dispatch(ctx, w)
		case w.Kind == "cancel":
			err = d.cancelTask(ctx, w)
			if err == nil && w.TargetRole == "worker" {
				err = d.deliver(ctx, w, record)
			}
		case w.Kind == "wake" && !w.Notification:
			if err = d.wake(ctx, w); err != nil {
				var fault *collabclient.HTTPError
				if errors.As(err, &fault) {
					continue
				}
				return err
			}
		case w.Notification || slices.Contains([]string{"steer", "message", "reply", "result_available", "question", "worker_joined", "worker_message_notice", "worker_ready"}, w.Kind):
			err = d.deliver(ctx, w, record)
		}
		if err != nil {
			var fault *collabclient.HTTPError
			if errors.As(err, &fault) || errors.Is(err, host.ErrBusy) || errors.Is(err, host.ErrUnavailable) {
				continue
			}
			return err
		}
	}
	return nil
}

func (d *Daemon) wake(ctx context.Context, w work) error {
	if !d.Host.Probe().Resume {
		return nil
	}
	routers, err := d.Store.Rows(localstore.Router)
	if err != nil {
		return err
	}
	active := 0
	for _, record := range routers {
		var current row
		if err := json.Unmarshal(record.JSON, &current); err != nil {
			return err
		}
		if current.State != "completed" {
			active++
		}
	}
	if active >= 3 {
		return nil
	}
	existing, found, err := d.get(localstore.Router, w.Space)
	if err != nil {
		return err
	}
	if found && (existing.Work == w.ID || existing.State != "completed") {
		return nil
	}
	var claim work
	if err = d.post(ctx, collabclient.Route("claims"), "wake:"+w.ID, object{"daemon_id": d.ID, "work_id": w.ID}, &claim); err != nil {
		return err
	}
	if claim.Claim == "" || claim.Kind != "wake" || claim.Daemon != d.ID || claim.Space != w.Space || claim.ID != w.ID ||
		claim.State != "claimed" || claim.Session != w.Session {
		return errors.New("unconfirmed Router claim")
	}
	r := row{ID: w.Space, Space: w.Space, State: "starting", ControllerGrant: digest([]byte(d.Token)), Spec: host.Spec{Claim: claim.Claim, Session: claim.Session, Work: w.ID, Space: w.Space, Scope: claim.Scope}}
	if err = d.persist(localstore.Router, r); err != nil {
		return err
	}
	token, err := d.role(ctx, object{"role": "router", "space_id": w.Space, "claim_id": r.Claim})
	if err != nil {
		return err
	}
	spec := r.Spec
	spec.Credential = token
	proof, startErr := d.Host.StartRouter(ctx, spec)
	if startErr != nil || !proof.Verified || !proof.Owned || proof.Claim != r.Claim || proof.Session == "" ||
		r.Session != "" && r.Session != proof.Session {
		r.State = "unknown"
		return d.stage(localstore.Router, r, "unknown", object{})
	}
	r.State, r.Session = "running", proof.Session
	r.NativeThread = proof.Thread
	r.CredentialPending = d.Host.Refresh(ctx, r.Spec, token) != nil
	if err := d.stage(localstore.Router, r, "started", object{"session_id": r.Session}); err != nil {
		return err
	}
	if d.Mode != "mock" && d.Host.Probe().Backend != "exec" {
		if err := d.flush(ctx); err != nil {
			return err
		}
		spec := r.Spec
		spec.Work = "start:" + w.ID
		_, _ = d.Host.Input(ctx, spec, "Read the Connie project name and coordinate the requested work using the Connie tools.")
	}
	return nil
}

func (d *Daemon) deliver(ctx context.Context, w work, record localstore.Record) error {
	var review string
	if w.Kind == "message" && w.TargetRole == "router" && w.Approval != "" && w.Notification {
		var err error
		review, err = d.workerApprovalReminder(w)
		if err != nil {
			return err
		}
		if review == "" || d.Host.Probe().Backend == "exec" {
			return d.receipt(w, "unsupported", object{"delivery_reason": "host_unavailable"})
		}
	}
	routerInbox := w.Kind == "question" || w.Kind == "result_available" || w.Kind == "worker_ready" ||
		w.TargetRole == "router" && (w.Kind == "message" || w.Kind == "reply" || w.Kind == "worker_message_notice")
	withImages := w.Kind == "message" && w.TargetRole == "router" && !w.Notification && len(w.Images) > 0
	if routerInbox && !withImages && d.Host.Probe().Backend == "exec" {
		return d.receipt(w, "unsupported", object{"delivery_reason": "host_unavailable"})
	}
	if (w.TargetRole == "worker" || w.Kind == "steer") && !d.Host.Probe().Exclusive {
		return d.receipt(w, "unsupported", object{"delivery_reason": "host_unavailable"})
	}
	if w.Kind == "message" && w.TargetRole == "router" && len(w.Origin) != 0 && d.Host.Probe().Backend != "app-server" {
		return d.receipt(w, "unsupported", object{"delivery_reason": "host_unavailable"})
	}
	target, exists, err := d.get(localstore.Router, w.Space)
	var token string
	if w.Kind == "steer" {
		target, exists, err = d.get(localstore.Queue, w.Task)
	}
	if w.TargetRole == "worker" && w.Kind != "steer" {
		worker, ok, e := d.worker(w.Worker)
		if e != nil || !ok || worker.State != "attached" || worker.Space != w.Space {
			return e
		}
		target = row{Space: w.Space, State: "running", Worker: worker.ID, Spec: host.Spec{Session: worker.Session, Space: w.Space}}
		exists = true
		if w.InboxWorker != "" {
			if w.InboxWorker != worker.ID {
				return host.ErrBinding
			}
			token, err = d.controlledInboxCredential(ctx, worker, w.InboxEpoch)
			if err != nil {
				return err
			}
			var entry struct{ Data struct{ Read bool } }
			path := collabclient.Route("spaces", w.Space, "workers", worker.ID, "inbox", w.ID)
			if err := d.asRole(ctx, token, http.MethodGet, path, "", nil, &entry); err != nil {
				return err
			}
			if entry.Data.Read {
				w.Delivery = "read"
				return d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Inbox, w.ID, w) })
			}
		}
	}
	if err != nil {
		return err
	}
	if !exists || target.State != "running" || target.CredentialPending {
		return nil
	}
	var images []host.Image
	if withImages {
		images, err = d.messageImages(ctx, w)
		if err != nil {
			return err
		}
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(record.JSON, &raw); err != nil {
		return err
	}
	raw["delivery_state"] = json.RawMessage(`"dispatching"`)
	if err = d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Inbox, w.ID, raw) }); err != nil {
		return err
	}
	spec := target.Spec
	spec.Space, spec.Work = w.Space, w.ID
	spec.Worker, spec.Credential = target.Worker, token
	text := w.Text
	switch {
	case review != "":
		spec.ApprovalReview, text = w.Approval, review
	case w.InboxWorker != "":
		spec.InboxItem = w.ID
		text = managedInboxReminder(w.ID)
	case w.Kind == "worker_ready":
		spec.InboxItem, text = w.SourceItem, d.workerReadyReminder(ctx, w, target.Claim)
	case routerInbox:
		spec.InboxItem = w.ID
		if w.SourceItem != "" {
			spec.InboxItem = w.SourceItem
		}
		if len(images) == 0 {
			text = routerInboxReminder(w)
		}
		if w.Kind == "message" && !w.Notification {
			spec.ReplyMessageID = w.ID
		}
	}
	if text == "" {
		text = w.Instruction
	}
	if text == "" && len(images) == 0 {
		text = "Connie collaboration update for space " + w.Space
	}
	var proof host.Evidence
	if w.Kind == "steer" {
		proof, err = d.Host.Steer(ctx, spec, text)
		proof.Work = w.ID
	} else {
		proof, err = d.Host.Input(ctx, spec, text, images...)
	}
	if errors.Is(err, host.ErrBusy) {
		raw["delivery_state"] = json.RawMessage(`"queued"`)
		return d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Inbox, w.ID, raw) })
	}
	if errors.Is(err, agentadapter.ErrRejected) {
		return d.receipt(w, "failed", object{"delivery_reason": "host_rejected"})
	}
	if err != nil || !proof.Verified || proof.Work != w.ID || proof.Session != target.Session || target.Claim != "" && proof.Claim != target.Claim {
		return d.receipt(w, "unknown", object{"delivery_reason": "host_unconfirmed"})
	}
	details := object{"session_id": target.Session, "receipt_id": "host:" + w.ID}
	if w.TargetRole != "worker" && w.Kind != "steer" {
		details["claim_id"] = target.Claim
	}
	if w.Kind == "steer" {
		details["turn_id"] = proof.Turn
	}
	return d.receipt(w, "delivered", details)
}

func (d *Daemon) messageImages(ctx context.Context, w work) ([]host.Image, error) {
	if len(w.Images) > 4 {
		return nil, errors.New("too many message images")
	}
	images := make([]host.Image, 0, len(w.Images))
	total := 0
	for _, image := range w.Images {
		total += image.Size
		if image.Size <= 0 || image.Size > detailLimit || total > 8<<20 {
			return nil, errors.New("invalid message image size")
		}
		path := collabclient.Route("spaces", w.Space, "messages", w.ID, "images", image.ID)
		payload, err := d.HTTP.GetBytes(ctx, path, d.Token, image.Size)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(payload)
		if len(payload) != image.Size || hex.EncodeToString(sum[:]) != image.Hash || http.DetectContentType(payload) != image.MediaType {
			return nil, errors.New("message image failed verification")
		}
		images = append(images, host.Image{MediaType: image.MediaType, Bytes: payload})
	}
	return images, nil
}

func (d *Daemon) receipt(w work, state string, details object) error {
	id := "delivery:" + w.ID + ":" + state
	details["work_id"], details["delivery_state"] = w.ID, state
	w.Delivery = state
	return d.Store.Transaction(func(t *localstore.Tx) error {
		if err := t.Save(localstore.Inbox, w.ID, w); err != nil {
			return err
		}
		return t.Save(localstore.Outbox, id, object{"work_id": w.ID, "payload": details})
	})
}

func (d *Daemon) Ready() bool {
	return d.ready.Load()
}
