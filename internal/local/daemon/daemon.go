// Package daemon runs the local collaboration journal and work loop.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/local/localstore"
)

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

	refreshCapabilities atomic.Bool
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

func (d *Daemon) Cycle(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if runtime, ok := d.Host.(interface{ RetryRouterReplies() }); ok {
		runtime.RetryRouterReplies()
	}
	refresh := d.refreshCapabilities.Swap(false)
	if !d.ready.Load() || refresh {
		c := d.Host.Probe()
		caps := object{"ws_wakeup": true, "http_fallback": true, "resume": c.Resume,
			"orphan_reconcile": c.Resume || c.Exclusive, "visible_spawn": c.Visible, "background_spawn": c.BackgroundSpawn,
			"bind_existing":   c.BindExisting,
			"steer_supported": c.Steer, "exclusive_turn": c.Exclusive, "input_busy": c.InputBusy,
			"tools": []string{"codex"}, "host_mode": d.Mode}
		if err := d.post(ctx, d.path()+"/capabilities", identity.ID(), object{"capabilities": caps}, nil); err != nil {
			if !d.ready.Load() {
				return err
			}
			d.refreshCapabilities.Store(true)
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

func (d *Daemon) Ready() bool { return d.ready.Load() }
