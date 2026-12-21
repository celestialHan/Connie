package auth

import (
	"container/heap"
	"context"
	"sync"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
)

// Only the binding identity and its deadline are retained. Refresh re-reads
// the committed execution after Team admits the refresh.
type renewals struct {
	restored   func()
	store      *store.Store
	host       CredentialHost
	client     *Client
	runRenewal RunRenewal
	mu         sync.Mutex
	deadlines  map[grantKey]*deadline
	queue      renewalQueue
	wake       chan struct{}
}

type grantKey struct {
	space, id, claim, session string
	table                     store.Table
}

type deadline struct {
	key   grantKey
	at    time.Time
	index int // -1 while a refresh is in flight
}

// Only the earliest registration arms the timer. An empty queue waits for a signal.
type renewalQueue []*deadline

func (q renewalQueue) Len() int           { return len(q) }
func (q renewalQueue) Less(i, j int) bool { return q[i].at.Before(q[j].at) }
func (q renewalQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}
func (q *renewalQueue) Push(value any) {
	d := value.(*deadline)
	d.index = len(*q)
	*q = append(*q, d)
}
func (q *renewalQueue) Pop() any {
	last := len(*q) - 1
	d := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	d.index = -1
	return d
}

func (r *renewals) resetRenewals() {
	r.mu.Lock()
	clear(r.deadlines)
	r.queue = nil
	r.mu.Unlock()
	r.signal()
}

func (r *renewals) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *renewals) RegisterCredential(binding model.Execution, grant Credential) {
	if binding.State != "running" || binding.Space == "" || binding.Claim == "" || binding.Session == "" {
		return
	}
	table := store.Router
	if binding.Task != "" {
		table = store.Queue
		if binding.ID != binding.Task {
			return
		}
	} else if binding.ID != binding.Space || binding.Launch != "" {
		return
	}
	key := grantKey{space: binding.Space, id: binding.ID, claim: binding.Claim, session: binding.Session, table: table}
	var at time.Time
	if !binding.CredentialPending && grant.Token != "" {
		at = grant.RefreshAt()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if d := r.deadlines[key]; d != nil {
		// Replaying a healthy snapshot must not force renewal. A shorter
		// grant or a pending recovery may bring the deadline forward.
		if d.index >= 0 && (binding.CredentialPending || grant.Token != "") && at.Before(d.at) {
			d.at = at
			heap.Fix(&r.queue, d.index)
			if d.index == 0 {
				r.signal()
			}
		}
		return
	}
	d := &deadline{key: key, at: at}
	r.deadlines[key] = d
	heap.Push(&r.queue, d)
	if d.index == 0 {
		r.signal()
	}
}

func (r *renewals) RunRenewals(ctx context.Context) {
	var jobs sync.WaitGroup
	defer r.resetRenewals()
	defer jobs.Wait()
	var timer *time.Timer
	for ctx.Err() == nil {
		var due <-chan time.Time
		r.mu.Lock()
		for len(r.queue) > 0 {
			d := r.queue[0]
			if wait := time.Until(d.at); wait > 0 {
				if timer == nil {
					timer = time.NewTimer(wait)
					defer timer.Stop()
				} else {
					timer.Reset(wait)
				}
				due = timer.C
				break
			}
			heap.Pop(&r.queue)
			jobs.Go(func() { r.refresh(ctx, d) })
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
			if timer != nil {
				timer.Stop()
			}
		case <-due:
		}
	}
}

func (r *renewals) refresh(ctx context.Context, d *deadline) {
	key := d.key
	target := RenewalTarget{Space: key.space, Session: key.session, Router: key.table == store.Router}
	if r.runRenewal(ctx, target, func() { r.refreshCurrent(ctx, d) }) {
		return
	}
	// An invalidated deadline may already have been replaced by a new registration.
	r.mu.Lock()
	if r.deadlines[key] == d {
		delete(r.deadlines, key)
	}
	r.mu.Unlock()
}

func (r *renewals) refreshCurrent(ctx context.Context, d *deadline) {
	key := d.key
	r.mu.Lock()
	current := r.deadlines[key] == d
	r.mu.Unlock()
	if !current {
		return
	}
	// The binding may have been replaced while we waited. Never write back
	// the old snapshot over a cancellation or completed execution.
	b, found, err := r.store.GetExecution(key.table, key.id)
	var next time.Time
	if err != nil {
		next = time.Now().Add(time.Second)
	} else if found && b.State == "running" && b.Space == key.space && b.Session == key.session && b.Claim == key.claim {
		next = r.renew(ctx, key.table, b)
	}
	r.mu.Lock()
	if r.deadlines[key] == d {
		if next.IsZero() {
			delete(r.deadlines, key)
		} else {
			d.at = next
			heap.Push(&r.queue, d)
			if d.index == 0 {
				r.signal()
			}
		}
	}
	r.mu.Unlock()
}

func (r *renewals) renew(ctx context.Context, table store.Table, binding model.Execution) time.Time {
	binding.Spec.Space = binding.Space
	retry := time.Now().Add(3 * time.Second)
	proof, err := r.host.Reconcile(ctx, binding.Spec)
	if err != nil || !proof.Verified || !proof.Owned || proof.State != "running" || proof.Claim != binding.Claim || proof.Session != binding.Session {
		return retry
	}
	var grant Credential
	if table == store.Queue {
		grant, err = r.client.WorkerCredential(ctx, r.host, binding)
	} else {
		grant, err = r.client.RouterCredential(ctx, binding.Space, binding.Claim)
	}
	if err != nil || ctx.Err() != nil || r.host.Refresh(ctx, binding.Spec, grant.Token) != nil {
		return retry
	}
	if binding.CredentialPending {
		binding.CredentialPending = false
		if r.store.SaveExecution(table, binding) != nil {
			return retry
		}
		if r.restored != nil {
			r.restored()
		}
	}
	if !grant.RefreshAt().After(time.Now()) {
		return retry
	}
	return grant.RefreshAt()
}
