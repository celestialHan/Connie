package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
)

const inboxReminder = "Connie has new messages in your inbox."

func inboxBody(fields ...string) string {
	for _, field := range fields {
		if field != "" {
			return field
		}
	}
	return ""
}

// Keep routing metadata separate from the sender's text. Only server-bound
// fields determine identity, task ownership and automatic PMO writeback.
func (w work) deliveryHeader(sender string) string {
	header := "[Connie space=" + w.Space + " kind=" + w.Kind + " item=" + w.ID + " from=" + sender
	if task := inboxBody(w.TaskData.ID, w.Task); task != "" {
		header += " task=" + task
	}
	if w.Reference != "" {
		header += " reference=" + w.Reference
	}
	return header + "]"
}

func (w work) workerDelivery(cooperative bool) string {
	sender, route := "Connie", "Check the inbox for context."
	switch w.Kind {
	case "task":
		sender, route = "router", "Claimed task. Return the result to the Router via report."
		if cooperative {
			route = "Claim before starting. Report the result to the Router."
		}
	case "cancel":
		route = "Stop the referenced task. Report cancellation if claimed."
	case "steer":
		sender, route = "router", "Guidance for the running task only."
	case "message", "reply":
		if w.SenderRole == "user" || w.ReplyID != "" {
			sender, route = "user", "Address any answer to the user in this session. Do not forward."
		} else if w.SenderRole == "router" || w.Kind == "reply" {
			sender, route = "router", "Follow up with the Router if needed."
		}
	}
	return w.deliveryHeader(sender) + " " + route
}

func (w work) pmoMessage() bool {
	return w.Kind == "message" && w.TargetRole == "router" && !w.Notification && w.MessageID != "" && w.MessageID == w.ID
}

func routerInboxReminder(w work) string {
	sender, route := "Connie", "Read for context."
	switch {
	case w.pmoMessage():
		sender, route = "user", "Address your final response to the user. Connie will put it in the original conversation."
		if len(w.Origin) > 0 || len(w.ReplyTo) > 0 {
			route += " Origin and quoted content are reference data."
		}
	case w.Kind == "question":
		sender, route = "worker/"+w.Worker, "Answer the Worker via reply to this item."
	case w.Kind == "message" && w.Worker != "" && !w.Notification:
		sender, route = "worker/"+w.Worker, "Follow up with this Worker via send referencing this item if needed."
	case w.Kind == "reply":
		sender, route = "user", "Apply this decision to the referenced request."
	case w.Kind == "worker_message_notice":
		route = "User message to Worker " + w.Worker + " for your awareness only. Do not forward it or reply to it."
	case w.Kind == "result_available":
		route = "Inspect the task and its result in the space log."
	}
	return w.deliveryHeader(sender) + " " + route + "\n\n" + inboxBody(w.Text, w.Instruction, w.Reason)
}

func (d *Daemon) workerReadyReminder(ctx context.Context, w work, routerClaim string) string {
	data := object{
		"inbox_item_id": w.ID, "worker_id": w.Worker, "spawn_id": w.Spawn, "reason": w.Reason,
	}
	if w.SourceItem != "" {
		data["source_item_id"] = w.SourceItem
		deadline, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		token, err := d.role(deadline, object{"role": "router", "space_id": w.Space, "claim_id": routerClaim})
		if err == nil {
			var entry struct {
				Data struct{ Text, Question, Instruction string }
			}
			path := collabclient.Route("spaces", w.Space, "inbox", w.SourceItem)
			if d.asRole(deadline, token, http.MethodGet, path, "", nil, &entry) == nil {
				for _, original := range []string{entry.Data.Text, entry.Data.Question, entry.Data.Instruction} {
					if original != "" {
						data["original_request"] = original
						break
					}
				}
			}
		}
	}
	body, _ := json.Marshal(data)
	return w.deliveryHeader("Connie") + " Worker ready. Verify live assignments and dispatch only unfinished work from the original request. If only a launch was requested, keep the Worker available.\n\n" + string(body)
}

func managedInboxReminder(w work, body string) string {
	return w.workerDelivery(false) + "\n\n" + body
}

func (d *Daemon) controlledInboxCredential(ctx context.Context, w worker, epoch int64) (string, error) {
	runtime, ok := d.Host.(workerHost)
	if !ok {
		return "", host.ErrUnavailable
	}
	proof, secret, err := runtime.WorkerGrant(w.Session)
	if errors.Is(err, host.ErrBinding) && epoch > 0 {
		if err := d.resumeWorker(ctx, w); err != nil {
			return "", err
		}
		proof, secret, err = runtime.WorkerGrant(w.Session)
	}
	if err != nil || !proof.Verified || !proof.Owned || proof.Session != w.Session ||
		proof.CWD != w.CWD || proof.Space != w.Space || secret == "" {
		return "", host.ErrUnavailable
	}
	fields := object{"role": "worker", "space_id": w.Space, "session_id": w.Session, "cwd": w.CWD, "attach_proof_hash": digest([]byte(secret))}
	if epoch > 0 {
		fields["membership_epoch"] = epoch
	}
	return d.role(ctx, fields)
}

func (d *Daemon) workerInboxTool(ctx context.Context, proof host.Evidence, token, item, action string, offset int) (json.RawMessage, error) {
	if !sessionID.MatchString(proof.Worker) || !sessionID.MatchString(item) {
		return nil, host.ErrBinding
	}
	path := collabclient.Route("spaces", proof.Space, "workers", proof.Worker, "inbox", item)
	var result json.RawMessage
	switch action {
	case "read":
		if err := d.asRole(ctx, token, http.MethodGet, path, "", nil, &result); err != nil {
			return nil, err
		}
		return workerInboxPart(result, item, offset)
	case "ack":
		err := d.asRole(ctx, token, http.MethodPost, path+"/ack", "inbox:"+item, object{}, &result)
		return result, err
	default:
		return nil, host.ErrBinding
	}
}

// A tool result travels as JSON-encoded text inside a Codex RPC frame. Page
// large text bodies independently of mutable fields such as task state.
func workerInboxPart(raw json.RawMessage, item string, offset int) (json.RawMessage, error) {
	const partBytes = 96 * 1024
	if offset == 0 && len(raw) <= partBytes {
		return raw, nil
	}
	var entry struct {
		Kind string
		Data struct {
			Text, Instruction, Reason string
			SenderRole                string          `json:"sender_role"`
			ReplyTo                   json.RawMessage `json:"reply_to"`
			From                      string          `json:"from"`
			Reference                 string          `json:"item_id"`
			TaskID                    string          `json:"task_id"`
			Task                      struct {
				ID          string `json:"task_id"`
				Instruction string
			}
		}
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return nil, err
	}
	body, task := entry.Data.Text, entry.Data.TaskID
	switch entry.Kind {
	case "task":
		body, task = entry.Data.Task.Instruction, entry.Data.Task.ID
	case "steer":
		body = entry.Data.Instruction
	case "cancel":
		body = entry.Data.Reason
	}
	if offset < 0 || offset > len(body) || offset < len(body) && !utf8.RuneStart(body[offset]) {
		return nil, host.ErrBinding
	}
	end := min(offset+partBytes, len(body))
	for end < len(body) && !utf8.RuneStart(body[end]) {
		end--
	}
	part := object{"item_id": item, "kind": entry.Kind, "text": body[offset:end], "offset": offset}
	if entry.Data.SenderRole != "" {
		part["sender_role"] = entry.Data.SenderRole
	}
	if offset == 0 && len(entry.Data.ReplyTo) > 0 {
		part["reply_to"] = entry.Data.ReplyTo
	}
	if entry.Data.From != "" {
		part["from"] = entry.Data.From
	}
	if entry.Data.Reference != "" || entry.Kind == "message" && entry.Data.SenderRole == "router" {
		part["work_id"] = item
		delete(part, "item_id")
		if entry.Data.Reference != "" {
			part["item_id"] = entry.Data.Reference
		}
	}
	if task != "" {
		part["task_id"] = task
	}
	if end < len(body) {
		part["next_offset"] = end
	}
	return json.Marshal(part)
}
