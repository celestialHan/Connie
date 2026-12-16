package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
	"connie/internal/pkg/slogx"
	"connie/skills"
)

type cooperativeInboxItem struct {
	Cursor int64
	Kind   string
	Data   struct {
		SenderRole     string `json:"sender_role"`
		Reference      string `json:"item_id"`
		ReplyID        string `json:"reply_id"`
		TaskID         string `json:"task_id"`
		Work           string `json:"work_id"`
		Space          string `json:"space_id"`
		Worker         string `json:"inbox_worker_id"`
		Epoch          int64  `json:"membership_epoch"`
		State          string `json:"delivery_state"`
		Read           bool   `json:"read"`
		DetailRequired bool   `json:"detail_required"`
		Text, Reason   string
		Task           struct {
			ID          string `json:"task_id"`
			Instruction string
			State       string
			Cancel      bool `json:"cancel_requested"`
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
	policy, err := host.LoadPolicy(d.home)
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
		if !policy.History.Allows(member.Session) {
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
	suffix := member.ID + ":" + strconv.FormatInt(member.Epoch, 10)
	key, guideKey := "cooperative-delivery:"+suffix, "cooperative-guidance:v1:"+suffix
	var cursor int64
	var introduced bool
	if err := d.Store.Transaction(func(tx *localstore.Tx) error {
		if _, err := tx.Get(localstore.Sessions, guideKey, &introduced); err != nil {
			return err
		}
		_, err := tx.Get(localstore.Sessions, key, &cursor)
		return err
	}); err != nil {
		return err
	}
	save := func(position int64, withGuide bool) error {
		return d.Store.Transaction(func(tx *localstore.Tx) error {
			if !introduced {
				if err := tx.Save(localstore.Sessions, guideKey, withGuide); err != nil {
					return err
				}
			}
			return tx.Save(localstore.Sessions, key, position)
		})
	}
	var page struct{ Items []cooperativeInboxItem }
	path := collabclient.Route("spaces", member.Space, "workers", member.ID, "inbox")
	var token string
	for _, refresh := range []bool{false, true} {
		d.mu.Lock()
		creds, err := d.coopRole(ctx, member, "", "", refresh)
		d.mu.Unlock()
		if err == nil {
			token = creds.Token
			err = d.asRole(ctx, token, http.MethodGet, path+"?after="+strconv.FormatInt(cursor, 10), "", nil, &page)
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
	start := cursor
	cursor, prompt, err := d.cooperativePrompt(ctx, member, token, path, page.Items, cursor, introduced)
	if err != nil {
		return err
	}
	if cursor == start {
		return nil
	}
	// One reminder can cover the whole page. Persist the send boundary
	// before invoking Codex so an uncertain result cannot duplicate it.
	if err := save(cursor, prompt != ""); err != nil {
		return err
	}
	if prompt != "" {
		if err := queue(ctx, thread, prompt); err != nil {
			if errors.Is(err, host.ErrUnavailable) {
				return errors.Join(err, save(start, false))
			}
			unconfirmed()
		}
	}
	return nil
}

func (d *Daemon) cooperativePrompt(ctx context.Context, member membership, token, path string, items []cooperativeInboxItem, cursor int64, introduced bool) (int64, string, error) {
	header := "Connie inbox session=" + member.Session + ". Read and acknowledge each item."
	if !introduced {
		header += "\n" + skills.CooperativeGuidance(member.Space, member.ID)
	}
	var prompt strings.Builder
	prompt.WriteString(header)
	// Codex queue takes the prompt in one argument. Leave room below the Linux
	// per-argument limit and deliver the remaining items on the next poll.
	const maxPromptBytes = 120 * 1024
	const truncated = "\n[Read the full body in the inbox before acting.]"
	for _, item := range items {
		if !item.matches(member, cursor) {
			return cursor, "", host.ErrBinding
		}
		if item.Data.DetailRequired && !item.Data.Read && item.Data.State != "read" {
			var detail cooperativeInboxItem
			if err := d.asRole(ctx, token, http.MethodGet, path+"/"+item.Data.Work, "", nil, &detail); err != nil {
				return cursor, "", err
			}
			if !detail.matches(member, cursor) || detail.Cursor != item.Cursor || detail.Data.Work != item.Data.Work || detail.Kind != item.Kind {
				return cursor, "", host.ErrBinding
			}
			item = detail
		}
		if item.needsReminder() {
			label := "\n\n" + item.delivery() + "\n"
			body := strings.ReplaceAll(inboxBody(item.Data.Text, item.Data.Task.Instruction, item.Data.Reason), "\x00", "\\u0000")
			budget := maxPromptBytes - prompt.Len() - len(label)
			if len(body) > budget {
				if prompt.Len() > len(header) {
					break
				}
				if budget < len(truncated) {
					return cursor, "", host.ErrBinding
				}
				end := budget - len(truncated)
				for !utf8.RuneStart(body[end]) {
					end--
				}
				body = body[:end] + truncated
			}
			prompt.WriteString(label)
			prompt.WriteString(body)
		}
		cursor = item.Cursor
	}
	if prompt.Len() == len(header) {
		return cursor, "", nil
	}
	return cursor, prompt.String(), nil
}

func (item cooperativeInboxItem) delivery() string {
	data := item.Data
	w := work{Space: data.Space, ID: data.Work, Kind: item.Kind, SenderRole: data.SenderRole,
		Reference: data.Reference, ReplyID: data.ReplyID, Task: inboxBody(data.Task.ID, data.TaskID)}
	return w.workerDelivery(true)
}

func (item cooperativeInboxItem) matches(member membership, cursor int64) bool {
	entry := item.Data
	return item.Cursor > cursor && entry.Space == member.Space &&
		entry.Worker == member.ID && entry.Epoch == member.Epoch && sessionID.MatchString(entry.Work)
}

func (item cooperativeInboxItem) needsReminder() bool {
	entry := item.Data
	if entry.Read || entry.State == "read" {
		return false
	}
	switch item.Kind {
	case "message", "reply", "cancel":
		return true
	case "task":
		return entry.Task.State == "accepted" && !entry.Task.Cancel && sessionID.MatchString(entry.Task.ID)
	}
	return false
}

func (d *Daemon) queueCodexMessage(ctx context.Context, thread, prompt string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	binary := agentadapter.ResolveCodex(ctx)
	if binary == "" {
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
