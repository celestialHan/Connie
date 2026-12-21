package runtime

import (
	"context"
	"os"
	"os/exec"
	"time"

	"connie/internal/daemon/runtime/adapter"
)

type reminderProvider interface {
	provider
	Reminders(user string) reminderQueue
}

type reminderQueue interface {
	Resolve(ctx context.Context, history Selection, sessions map[string]string) (map[string]string, error)
	Queue(ctx context.Context, thread, prompt string) error
}

// Thread is diagnostic only. Delivery stays bound to the resolved native
// thread even if a caller changes the display value or passes a zero target.
type ReminderTarget struct {
	Thread string
	send   func(ctx context.Context, text string) error
}

// ResolveReminderTargets shares one discovery pass across sessions of the same agent type.
func (service) ResolveReminderTargets(ctx context.Context, agentType string, history Selection, sessions map[string]string) (map[string]ReminderTarget, error) {
	provider, ok := lookup(agentType).provider.(reminderProvider)
	if agentType == "" || !ok {
		return nil, ErrUnavailable
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	q := provider.Reminders(user)
	threads, err := q.Resolve(ctx, history, sessions)
	if err != nil {
		return nil, err
	}
	targets := make(map[string]ReminderTarget)
	for session := range sessions {
		thread := threads[session]
		if thread == "" {
			continue
		}
		targets[session] = bindReminder(q, thread)
	}
	return targets, nil
}

func bindReminder(q reminderQueue, thread string) ReminderTarget {
	return ReminderTarget{Thread: thread, send: func(ctx context.Context, text string) error {
		return q.Queue(ctx, thread, text)
	}}
}

// SendReminder hands off to the resolved session. Success does not mean the
// agent has read the inbox.
func (service) SendReminder(ctx context.Context, target ReminderTarget, text string) error {
	if target.send == nil || text == "" {
		return ErrUnavailable
	}
	return target.send(ctx, text)
}

func (p codex) Reminders(user string) reminderQueue {
	return codexQueue{home: adapter.CodexHome(user, os.Getenv(p.HomeEnv()))}
}

type codexQueue struct{ home string }

func (q codexQueue) Resolve(ctx context.Context, history Selection, sessions map[string]string) (map[string]string, error) {
	allowed := make(map[string]string)
	for id, cwd := range sessions {
		if history.Allows(id) {
			allowed[id] = cwd
		}
	}
	return adapter.CodexThreads(ctx, q.home, allowed), nil
}

func (q codexQueue) Queue(ctx context.Context, thread, prompt string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	binary := adapter.ResolveCodex(ctx)
	if binary == "" {
		return ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, binary, "queue", "--thread", thread, "--message", prompt)
	cmd.Env = append(os.Environ(), "CODEX_HOME="+q.home)
	cmd.Dir = q.home
	if !adapter.CodexThreadIdle(ctx, q.home, thread) {
		return ErrBusy
	}
	if err := cmd.Start(); err != nil {
		return ErrUnavailable
	}
	return cmd.Wait()
}
