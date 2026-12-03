package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/internal/pkg/slogx"
)

type cooperativeInboxItem struct {
	Cursor int64
	Kind   string
	Data   struct {
		Work   string `json:"work_id"`
		Space  string `json:"space_id"`
		Worker string `json:"inbox_worker_id"`
		Epoch  int64  `json:"membership_epoch"`
		State  string `json:"delivery_state"`
		Read   bool   `json:"read"`
		Task   struct {
			ID     string `json:"task_id"`
			State  string
			Cancel bool `json:"cancel_requested"`
		}
	}
}

func (d *Daemon) deliverCooperativeInbox(ctx context.Context, logger *slog.Logger) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if d.Ready() {
				err := d.deliverCooperativePage(ctx, d.queueCodexMessage, func() {
					slogx.Emit(logger, slog.LevelWarn, "daemon", "cooperative.delivery_unconfirmed")
				})
				if err != nil && ctx.Err() == nil {
					slogx.Emit(logger, slog.LevelWarn, "daemon", "cooperative.inbox_unavailable")
				}
			}
		}
	}
}

func (d *Daemon) deliverCooperativePage(ctx context.Context, queue func(ctx context.Context, thread, prompt string) error, unconfirmed func()) error {
	rows, err := d.Store.Rows(localstore.Sessions)
	if err != nil {
		return err
	}
	var members []membership
	sessions := make(map[string]string)
	for _, row := range rows {
		if !strings.HasPrefix(row.ID, "cooperative:") {
			continue
		}
		var member membership
		if err := json.Unmarshal(row.JSON, &member); err != nil {
			return err
		}
		if member.Mode != "cooperative" || member.State != "attached" ||
			agentadapter.Tool(member.Tool) != "codex" || len(member.Session) != len("cs_")+64 {
			continue
		}
		sessions[member.Session] = member.CWD
		members = append(members, member)
	}
	threads := agentadapter.CodexThreads(ctx, d.codexHome, sessions)
	var failure error
	for _, member := range members {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if thread := threads[member.Session]; thread != "" {
			failure = errors.Join(failure, d.deliverMemberInbox(ctx, member, thread, queue, unconfirmed))
		}
	}
	return failure
}

func (d *Daemon) deliverMemberInbox(ctx context.Context, member membership, thread string,
	queue func(ctx context.Context, thread, prompt string) error, unconfirmed func()) error {
	key := "cooperative-delivery:" + member.ID + ":" + strconv.FormatInt(member.Epoch, 10)
	var cursor int64
	if err := d.Store.Transaction(func(tx *localstore.Tx) error {
		_, err := tx.Get(localstore.Sessions, key, &cursor)
		return err
	}); err != nil {
		return err
	}
	save := func(position int64) error {
		return d.Store.Transaction(func(tx *localstore.Tx) error {
			return tx.Save(localstore.Sessions, key, position)
		})
	}
	var page struct{ Items []cooperativeInboxItem }
	path := collabclient.Route("spaces", member.Space, "workers", member.ID, "inbox") + "?after=" + strconv.FormatInt(cursor, 10)
	for _, refresh := range []bool{false, true} {
		d.mu.Lock()
		creds, err := d.coopRole(ctx, member, "", "", refresh)
		d.mu.Unlock()
		if err == nil {
			err = d.asRole(ctx, creds.Token, http.MethodGet, path, "", nil, &page)
		}
		var fault *collabclient.HTTPError
		switch {
		case err == nil:
		case !refresh && collabclient.IsAuthRejection(err):
			continue
		case errors.As(err, &fault) && (fault.Status == http.StatusForbidden || fault.Status == http.StatusNotFound):
			return nil // Detached or no longer authorized.
		default:
			return err
		}
		break
	}
	start, remind := cursor, false
	for _, item := range page.Items {
		entry := item.Data
		if item.Cursor <= cursor || entry.Space != member.Space ||
			entry.Worker != member.ID || entry.Epoch != member.Epoch || !sessionID.MatchString(entry.Work) {
			return host.ErrBinding
		}
		remind = remind || item.needsReminder(member)
		cursor = item.Cursor
	}
	if cursor == start {
		return nil
	}
	// One reminder can cover the whole page. Persist the send boundary
	// before invoking Codex so an uncertain result cannot duplicate it.
	if err := save(cursor); err != nil {
		return err
	}
	if remind {
		prompt := inboxReminder + " Run connie inbox --session " + member.Session + " --json to read them."
		if err := queue(ctx, thread, prompt); err != nil {
			if errors.Is(err, host.ErrUnavailable) {
				return errors.Join(err, save(start))
			}
			unconfirmed()
		}
	}
	return nil
}

func (item cooperativeInboxItem) needsReminder(member membership) bool {
	entry := item.Data
	if entry.Read || entry.State == "read" {
		return false
	}
	switch item.Kind {
	case "message", "reply", "cancel":
		return true
	case "task":
		return member.Eligible && entry.Task.State == "accepted" && !entry.Task.Cancel && sessionID.MatchString(entry.Task.ID)
	}
	return false
}

func (d *Daemon) queueCodexMessage(ctx context.Context, thread, prompt string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	binary := os.Getenv("CONNIE_CODEX_BIN")
	if binary == "" {
		binary = "codex"
	}
	if binary != "codex" && !filepath.IsAbs(binary) {
		return host.ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, binary, "queue", "--thread", thread, "--message", prompt)
	cmd.Env = append(os.Environ(), "CODEX_HOME="+d.codexHome)
	cmd.Dir = d.codexHome
	if err := cmd.Start(); err != nil {
		return host.ErrUnavailable
	}
	return cmd.Wait()
}
