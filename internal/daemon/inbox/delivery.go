package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/infra/slogx"
)

// Commit before crossing the Agent boundary. Only roll back a handoff when
// the adapter can prove nothing was sent.
func (d *service) deliver(ctx context.Context, target team.Destination, input runtime.Input, record messageRecord) error {
	if err := record.stage(d.Store, true); err != nil {
		return err
	}
	result := target(ctx, input)
	if result.Status == runtime.Deferred {
		if err := record.stage(d.Store, false); err != nil {
			return err
		}
		return runtime.ErrBusy
	}
	return record.finish(d, result)
}

func (d *service) deliverEvent(ctx context.Context, entry team.Entry, delivery team.Delivery) error {
	if delivery.Kind == team.Unsupported {
		if entry.RemindAt > 0 {
			entry.RemindAt = 0
			return d.Store.Transaction(func(tx *store.Tx) error { return tx.Save(store.Inbox, entry.ID, entry.Event) })
		}
		return d.unsupported(entry.Event)
	}
	record := messageRecord{Entry: entry, session: delivery.Session, claim: delivery.Claim, router: delivery.Router}
	if delivery.FirstUnread > 0 {
		record.key = "reminder:session:" + entry.Space + ":" + delivery.Session + ":" + strconv.FormatInt(entry.InboxEpoch, 10)
		last, err := d.lastReminder(record.key)
		if err != nil {
			return err
		}
		if last.active(delivery.FirstUnread) {
			return nil
		}
		record.next = nextReminder(delivery.FirstUnread)
	}
	if entry.RemindAt > 0 {
		return d.repeat(ctx, record, delivery)
	}
	return d.deliver(ctx, delivery.Target, delivery.Input, record)
}

// The original receipt remains final. A follow-up notification must never
// overwrite it or generate a second receipt after a Router replacement.
func (d *service) repeat(ctx context.Context, record messageRecord, delivery team.Delivery) error {
	save := func(until int64) error {
		w := record.Event
		w.RemindAt = until
		return d.Store.Transaction(func(tx *store.Tx) error {
			if until > 0 {
				if err := tx.Save(store.Sessions, record.key, record.next); err != nil {
					return err
				}
			}
			return tx.Save(store.Inbox, w.ID, w)
		})
	}
	if err := save(0); err != nil {
		return err
	}
	switch delivery.Target(ctx, delivery.Input).Status {
	case runtime.Delivered:
		return save(record.next.Until)
	case runtime.Deferred:
		return d.Store.Transaction(func(tx *store.Tx) error { return tx.Save(store.Inbox, record.ID, record.Event) })
	default:
		return nil
	}
}

type messageRecord struct {
	team.Entry

	session, claim string
	router         bool
	key            string
	next           reminder
}

func (r messageRecord) stage(db *store.Store, sending bool) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(r.Record.JSON, &raw); err != nil {
		return err
	}
	state := json.RawMessage(`"queued"`)
	if sending {
		state = json.RawMessage(`"dispatching"`)
	}
	raw["delivery_state"] = state
	return db.Transaction(func(t *store.Tx) error { return t.Save(store.Inbox, r.ID, raw) })
}

func (r messageRecord) finish(d *service, result runtime.DeliveryResult) error {
	w := r.Event
	if result.Status == runtime.Rejected {
		return d.receipt(w, "failed", object{"delivery_reason": "host_rejected"})
	}
	if result.Status != runtime.Delivered {
		return d.unconfirmed(w)
	}
	details := object{"session_id": r.session, "receipt_id": "host:" + w.ID}
	if r.router {
		details["claim_id"] = r.claim
	}
	if w.Kind == "steer" {
		details["turn_id"] = result.Turn
	}
	if r.key != "" {
		w.RemindAt = r.next.Until
		return d.saveReceipt(w, "delivered", details, r.key, r.next)
	}
	return d.receipt(w, "delivered", details)
}

// An interrupted dispatch may already have reached the Agent. Never replay it blindly.
func (d *service) unconfirmed(w model.Event) error {
	return d.receipt(w, "unknown", object{"delivery_reason": "host_unconfirmed"})
}

func (d *service) receipt(w model.Event, state string, details object) error {
	w.RemindAt = 0
	return d.saveReceipt(w, state, details, "", reminder{})
}

func (d *service) saveReceipt(w model.Event, state string, details object, key string, next reminder) error {
	id := "delivery:" + w.ID + ":" + state
	details["work_id"], details["delivery_state"] = w.ID, state
	w.Delivery = state
	return d.Store.Transaction(func(t *store.Tx) error {
		if key != "" {
			if err := t.Save(store.Sessions, key, next); err != nil {
				return err
			}
		}
		if err := t.Save(store.Inbox, w.ID, w); err != nil {
			return err
		}
		return t.Save(store.Outbox, id, object{"work_id": w.ID, "payload": details})
	})
}

func (d *service) unsupported(w model.Event) error {
	return d.receipt(w, "unsupported", object{"delivery_reason": "host_unavailable"})
}

type membership struct {
	space, worker string
	epoch         int64
}

type notices map[membership][]model.Event

// Native thread discovery is shared, but each member reads and delivers
// independently under its own session lock.
func (d *service) schedule(ctx context.Context, pending notices, access team.ReminderAccess) {
	for key := range pending {
		if _, busy := d.discovering.LoadOrStore(key, struct{}{}); busy {
			delete(pending, key)
			d.Retry()
		}
	}
	if len(pending) == 0 {
		return
	}
	d.deliveries.Go(func() {
		defer func() {
			for key := range pending {
				d.discovering.Delete(key)
			}
		}()
		if err := d.deliverNotices(ctx, pending, access); err != nil && ctx.Err() == nil {
			d.Retry()
		}
	})
}

// WaitForDeliveries drains discovery after the Engine closes admission to sessions.
func (d *service) WaitForDeliveries() { d.deliveries.Wait() }

type memberSession struct {
	model.Worker
	Mode      string `json:"attach_mode"`
	AgentType string `json:"tool,omitempty"`
}

// Resolve existing sessions in one pass per provider. The membership epoch
// prevents a delayed notice from being routed to a replacement session.
func (d *service) deliverNotices(ctx context.Context, pending notices, access team.ReminderAccess) error {
	rows, err := d.Store.Rows(store.Sessions)
	if err != nil {
		return err
	}
	env := d.Runtime
	byAgentType := make(map[string]map[string]string)
	var members []memberSession
	for _, row := range rows {
		if !strings.HasPrefix(row.ID, "cooperative:") {
			continue
		}
		var member memberSession
		if err := json.Unmarshal(row.JSON, &member); err != nil {
			return err
		}
		key := membership{member.Space, member.ID, member.Epoch}
		typeInfo := env.GetAgentTypeInfo(member.AgentType)
		if len(pending[key]) == 0 || member.Mode != "cooperative" || member.State != "attached" ||
			!typeInfo.SupportsReminder || len(member.Session) != len("cs_")+64 || row.ID != "cooperative:"+member.Session {
			continue
		}
		member.AgentType = typeInfo.Name
		if byAgentType[member.AgentType] == nil {
			byAgentType[member.AgentType] = make(map[string]string)
		}
		byAgentType[member.AgentType][member.Session] = member.CWD
		members = append(members, member)
	}

	targets := make(map[string]map[string]runtime.ReminderTarget)
	var failure error
	var history runtime.Selection
	if len(byAgentType) > 0 {
		history, err = access.ReadHistory()
		if err != nil {
			return err
		}
	}
	for agentType, sessions := range byAgentType {
		matches, err := env.ResolveReminderTargets(ctx, agentType, history, sessions)
		if err != nil {
			failure = errors.Join(failure, err)
			continue
		}
		targets[agentType] = matches
	}
	for _, member := range members {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		key := membership{member.Space, member.ID, member.Epoch}
		batch := pending[key]
		if len(batch) == 0 {
			continue
		}
		delete(pending, key)
		target, ok := targets[member.AgentType][member.Session]
		if !ok {
			d.discovering.Delete(key)
			failure = errors.Join(failure, runtime.ErrUnavailable)
			continue
		}
		d.deliveries.Go(func() {
			defer d.discovering.Delete(key)
			err := access.Notify(member.Worker, func(summary team.Summary) error {
				return d.notifyMember(ctx, member.Worker, batch, target, summary)
			})
			if err != nil && ctx.Err() == nil {
				d.Retry()
			}
		})
	}
	// Discard only local reminders for obsolete or unsupported bindings.
	// Never acknowledge their messages or route them to a new membership.
	for _, batch := range pending {
		failure = errors.Join(failure, d.clearNotices(batch))
	}
	return failure
}

// Persist a single outstanding reminder per membership. A new unread head
// reopens delivery immediately. A lost reminder can be repeated after a delay.
const reminderInterval = 5 * time.Minute

type reminder struct {
	First int64
	Until int64
}

func (d *service) lastReminder(key string) (reminder, error) {
	var last reminder
	err := d.Store.Transaction(func(tx *store.Tx) error {
		_, err := tx.Get(store.Sessions, key, &last)
		return err
	})
	return last, err
}

func (r reminder) active(first int64) bool {
	return first > 0 && r.First == first && time.Now().UnixMilli() < r.Until
}

func nextReminder(first int64) reminder {
	return reminder{First: first, Until: time.Now().Add(reminderInterval).UnixMilli()}
}

func (d *service) notifyMember(ctx context.Context, member model.Worker, batch []model.Event, target runtime.ReminderTarget, summary team.Summary) error {
	if summary.Count == 0 {
		return d.clearNotices(batch)
	}
	key := "reminder:member:" + member.Space + ":" + member.ID + ":" + strconv.FormatInt(member.Epoch, 10)
	last, err := d.lastReminder(key)
	if err != nil {
		return err
	}
	if last.active(summary.First) {
		return d.deferNotices(batch, last.Until)
	}
	text := prompt.CooperativeHeader(member.Session) + " " + prompt.InboxReminder(summary.Count, "connie inbox --session "+member.Session)
	if last.First == 0 {
		text += "\n" + prompt.CooperativeGuidance(member.Space, member.ID)
	}
	next := nextReminder(summary.First)
	// Persist before handoff. Restore the previous state only on definite refusal.
	save := func(value reminder) error {
		return d.Store.Transaction(func(tx *store.Tx) error { return tx.Save(store.Sessions, key, value) })
	}
	if err = save(next); err != nil {
		return err
	}
	err = d.Runtime.SendReminder(ctx, target, text)
	switch {
	case errors.Is(err, runtime.ErrBusy), errors.Is(err, runtime.ErrUnavailable):
		if err = save(last); err != nil {
			return err
		}
		return runtime.ErrBusy
	case err == nil:
		return d.deferNotices(batch, next.Until)
	default:
		slogx.Emit(d.Logger, slog.LevelWarn, "daemon", "cooperative.delivery_unconfirmed")
		return d.clearNotices(batch)
	}
}

// A single durable wakeup covers the batch, including after a restart.
func (d *service) deferNotices(batch []model.Event, until int64) error {
	return d.Store.Transaction(func(tx *store.Tx) error {
		for _, notice := range batch {
			if err := tx.Remove(store.Inbox, notice.ID); err != nil {
				return err
			}
		}
		wake := batch[len(batch)-1]
		wake.ID = store.ReminderID(wake.Space, wake.InboxWorker, wake.InboxEpoch)
		wake.RemindAt = until
		return tx.Save(store.Inbox, wake.ID, wake)
	})
}

// Only delete the snapshot we processed. A later scan may already have
// staged other notices for the same worker.
func (d *service) clearNotices(batch []model.Event) error {
	return d.Store.Transaction(func(tx *store.Tx) error {
		for _, notice := range batch {
			if err := tx.Remove(store.Inbox, notice.ID); err != nil {
				return err
			}
		}
		return nil
	})
}
