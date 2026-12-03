package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"unicode/utf8"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
)

const inboxReminder = "Connie has new messages in your inbox."

func routerInboxReminder(w work) string {
	prompt := inboxReminder + " Read the " + w.Kind + " item with connie inbox --space " + w.Space + " --item " + w.ID + " --json."
	prompt += " Acknowledge it after reading with connie inbox --space " + w.Space + " --ack " + w.ID + " --json."
	switch w.Kind {
	case "question":
		prompt += " Answer the Worker with connie reply --space " + w.Space + " --message " + w.ID + " --text \"<answer>\" --json."
	case "message":
		if !w.Notification {
			prompt += " Address your final response to the user. Connie will put it in the original conversation."
		}
	case "worker_message_notice":
		prompt += " The user already sent this message directly to the Worker. This is for your awareness only. Do not forward it or reply to it."
	case "result_available":
		prompt += " Inspect the task and its result in the space log."
	case "worker_ready":
		prompt += " The approved Worker is attached. Read the original request from source_item_id if present and use the spawn reason for context. Check workers and space for matching tasks. If the request is still pending and the work was not already assigned, dispatch it to the worker_id in the inbox item."
	}
	return prompt
}

func managedInboxReminder(item string) string {
	return inboxReminder + " Read item " + item + " with inbox (action=read, offset=0). Follow next_offset if present, then acknowledge with action=ack. If inbox is unavailable, use context repeatedly until no next_offset remains."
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
			SenderRole                string `json:"sender_role"`
			TaskID                    string `json:"task_id"`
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
	if task != "" {
		part["task_id"] = task
	}
	if end < len(body) {
		part["next_offset"] = end
	}
	return json.Marshal(part)
}
