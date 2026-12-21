package team

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/outbox"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/sessionlock"
	"connie/internal/daemon/team/internal/shared"
	"connie/internal/infra/slogx"
	"connie/internal/serverapi"
)

// ReminderAccess keeps discovery and delivery bound to the same Team.
type ReminderAccess struct {
	ReadHistory func() (runtime.Selection, error)
	Notify      func(member model.Worker, deliver func(summary Summary) error) error
}

// Inbox callbacks keep storage and the handoff to the runtime in one place.
type Inbox struct {
	Deliver     func(ctx context.Context, entry Entry, delivery Delivery) error
	Unconfirmed func(event model.Event) error
	Remind      func(ctx context.Context, events []model.Event, access ReminderAccess)
	Retry       func()
}

type Entry struct {
	model.Event
	Record store.Record
}

type recipientKind uint8

const (
	unhandled recipientKind = iota
	toRouter
	toWorker
	launch
)

// Worker IDs can also identify the sender. Only the event kind and the
// server's target role determine the recipient.
func recipient(e *model.Event) recipientKind {
	switch e.Kind {
	case "wake", "project_finished", "worker_joined", "worker_removed", "worker_ready", "question", "result_available":
		return toRouter
	case "spawn":
		return launch
	case CooperativeNotice, "task", "cancel", "steer":
		return toWorker
	case "message", "reply":
	case "worker_message_notice": // Already queued before the privacy change.
		return unhandled
	default:
		if !e.Notification {
			return unhandled
		}
	}
	switch e.TargetRole {
	case "worker":
		return toWorker
	case "router", "":
		return toRouter
	default:
		return unhandled
	}
}

// Events contains durable inbox entries grouped by project. Started is the
// oldest read in the batch, so a newer session mutation invalidates it.
type Events struct {
	Started  time.Time
	Projects map[string][]Entry
	Inbox    Inbox
	// Only a complete HTTP scan can establish that a claim is missing.
	// Pushes and local retries leave Snapshot nil.
	Snapshot *ExecutionSnapshot
}

type ExecutionSnapshot struct {
	Epoch  string
	Claims []model.Event
}

// HandleInboxEvents schedules each project once. A project may need recovery even
// when its inbox is empty. Only that project's deliveries wait for its checks.
func (s *service) HandleInboxEvents(ctx context.Context, events Events) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	recoveries, err := s.planRecovery(events.Snapshot)
	if err != nil {
		return err
	}
	s.sessions.ForgetBefore(events.Started)
	for space, entries := range events.Projects {
		if _, pending := recoveries[space]; !pending {
			s.submitSessions(ctx, events.Started, space, entries, nil, events.Inbox)
		}
	}
	for space, recovery := range recoveries {
		s.restoreAndSubmit(ctx, space, recovery, events)
	}
	return nil
}

// deliveryTarget describes when an event can reserve its session. Deferred events
// resolve the actual member during discovery, after the batch is scheduled.
type deliveryTarget struct {
	Mode reservationMode
	Key  sessionlock.Key
}

type reservationMode uint8

const (
	unresolved reservationMode = iota
	reserveNow
	reserveLater
)

func reserveTarget(key sessionlock.Key) deliveryTarget {
	return deliveryTarget{Mode: reserveNow, Key: key}
}

func (s *service) resolveSession(space string, entry Entry) (deliveryTarget, error) {
	switch recipient(&entry.Event) {
	case toRouter:
		// Router wake and replacement share the same logical slot.
		return reserveTarget(sessionlock.LogicalKey(space)), nil
	case toWorker, launch:
		return resolveWorker(s.store, space, entry.Event)
	default:
		return deliveryTarget{}, nil
	}
}

func resolveWorker(db *store.Store, space string, w model.Event) (deliveryTarget, error) {
	if w.Kind == shared.CooperativeNotice {
		return deliveryTarget{Mode: reserveLater}, nil
	}
	if w.Kind == "spawn" {
		return reserveTarget(sessionlock.SpawnKey(space, w.Spawn)), nil
	}
	id := cmp.Or(w.Worker, w.InboxWorker)
	switch w.Kind {
	case "task":
		id = w.TaskData.Worker
	case "steer", "cancel":
		task, found, err := db.GetExecution(store.Queue, w.Task)
		if err != nil {
			return deliveryTarget{}, err
		}
		if found && task.Session != "" {
			if task.Space != space || id != "" && task.Worker != "" && task.Worker != id {
				return deliveryTarget{}, runtime.ErrBinding
			}
			return reserveTarget(sessionlock.SessionKey(space, task.Session)), nil
		}
	}
	if id != "" {
		member, found, err := db.GetWorker(id)
		if err != nil {
			return deliveryTarget{}, err
		}
		if found && member.Space == space && member.Session != "" {
			return reserveTarget(sessionlock.SessionKey(space, member.Session)), nil
		}
	}
	// Older cancellations can precede the first local task record, without
	// any session ID. Serialize that tombstone with the next claim.
	if w.Kind == "cancel" {
		return reserveTarget(sessionlock.ProjectKey(space)), nil
	}
	return deliveryTarget{}, nil
}

// Group in durable row order before starting any session. A busy Worker
// leaves only its own rows pending. A stale snapshot never skips a head item.
func (s *service) submitSessions(ctx context.Context, since time.Time, space string, entries []Entry, barrier *sessionlock.Lock, inbox Inbox) {
	groups := make(map[sessionlock.Key][]Entry)
	var notifications []Entry
	for _, e := range entries {
		target, err := s.resolveSession(space, e)
		if err != nil {
			inbox.Retry()
			continue
		}
		var key sessionlock.Key
		switch target.Mode {
		case reserveNow:
			key = target.Key
		case reserveLater:
			notifications = append(notifications, e)
			continue
		case unresolved:
			if e.Delivery != "dispatching" {
				continue
			}
			// Reconcile an interrupted handoff even if its session has gone.
			key = sessionlock.ProjectKey(space)
		default:
			inbox.Retry()
			continue
		}
		groups[key] = append(groups[key], e)
	}
	if len(notifications) > 0 {
		// Only discovery is scheduled here. Each delivery takes its own
		// session lock after resolving the original member.
		if err := s.consume(ctx, notifications, inbox); err != nil {
			inbox.Retry()
		}
	}
	var locks map[sessionlock.Key]*sessionlock.Lock
	if barrier != nil {
		locks = barrier.Split(slices.Collect(maps.Keys(groups)))
	}
	for key, batch := range groups {
		lock := locks[key]
		if barrier == nil {
			lock = s.sessions.Try(key, since)
		}
		if lock == nil {
			inbox.Retry()
			continue
		}
		go func() {
			defer lock.ReleaseSession()
			if err := s.consume(ctx, batch, inbox); err != nil {
				inbox.Retry()
			}
		}()
	}
}

func (s *service) consume(ctx context.Context, entries []Entry, inbox Inbox) error {
	var pending []model.Event
	deferred := false
	for _, e := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.Kind != CooperativeNotice && e.Delivery == "dispatching" {
			if err := inbox.Unconfirmed(e.Event); err != nil {
				return err
			}
			continue
		}
		if deferred && e.Kind != "cancel" && e.Kind != "project_finished" {
			continue
		}
		if err := s.handle(ctx, e, inbox, &pending); err != nil {
			if errors.Is(err, outbox.ErrUnconfirmed) {
				// The sender owns the retry deadline. A committed ACK resumes the handoff.
				deferred = true
				continue
			}
			inbox.Retry()
			var fault *serverapi.HTTPError
			if errors.As(err, &fault) || errors.Is(err, runtime.ErrBusy) || errors.Is(err, runtime.ErrUnavailable) {
				// Lifecycle events must still reach a busy session.
				deferred = true
				continue
			}
			slogx.Emit(s.logger, slog.LevelWarn, "daemon", "daemon.dispatch_failed")
			return err
		}
	}
	if len(pending) > 0 {
		inbox.Remind(ctx, pending, ReminderAccess{
			ReadHistory: s.readHistory,
			Notify: func(member model.Worker, deliver func(summary Summary) error) error {
				return s.deliverReminder(ctx, member, deliver)
			},
		})
	}
	return nil
}

func (s *service) handle(ctx context.Context, entry Entry, inbox Inbox, pending *[]model.Event) error {
	w := entry.Event
	var owner role
	target := recipient(&w)
	switch target {
	case toRouter:
		owner = s.router
	case toWorker:
		owner = s.worker
	case launch:
		return s.launchWorker(ctx, w)
	default:
		return nil
	}
	delivery, err := owner.HandleInboxEvent(ctx, w)
	if err != nil {
		return err
	}
	switch delivery.Kind {
	case shared.RetireRouter:
		source := model.Spec{Space: w.Space, Claim: w.Claim, Session: w.Session}
		return s.completeRouter(source.ExecutionRef(), w.ID)
	case NoDelivery:
		return nil
	case Reminder:
		*pending = append(*pending, w)
		return nil
	case Direct, Unsupported:
		delivery.Router = target == toRouter
		return inbox.Deliver(ctx, entry, delivery)
	default:
		return runtime.ErrBinding
	}
}

// The Daemon can check unread counts only with the current member grant.
// Message bodies stay on the server until the external session asks for them.
func (s *service) getUnreadSummary(ctx context.Context, member model.Worker) (shared.Summary, error) {
	summary, err := auth.WithCredential(func(refresh bool) (string, error) {
		return s.inboxCredential(ctx, member, refresh)
	}, func(token string) (shared.Summary, error) {
		return (shared.Resources{Client: s.client}).Summary(ctx, token, member.Space, member.ID, "")
	})
	var fault *serverapi.HTTPError
	if errors.As(err, &fault) && !fault.CredentialStale && (fault.Status == http.StatusForbidden || fault.Status == http.StatusNotFound) {
		return shared.Summary{}, nil
	}
	return summary, err
}

// Notification targets are resolved asynchronously. Keep the membership
// stable across the summary read and handoff without exposing session locks.
func (s *service) deliverReminder(ctx context.Context, member model.Worker, deliver func(summary shared.Summary) error) error {
	lock := s.sessions.AcquireSession(ctx, member.Space, member.Session)
	if lock == nil {
		return nil
	}
	defer lock.ReleaseSession()
	summary, err := s.getUnreadSummary(ctx, member)
	if err != nil {
		return err
	}
	return deliver(summary)
}
