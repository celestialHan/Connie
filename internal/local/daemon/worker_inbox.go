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

const executeInboxAssignment = "This assignment was dispatched by the Router and is already authorized by the user. Carry out clearly assigned work directly. Do not ask the user whether to proceed."

func collaborationMessage(space string) string {
	return "This is a Connie collaboration message from space " + space + ". A Connie collaboration space is a shared workspace where a user, the Connie Router, and Workers coordinate messages, assignments, and results."
}

func inboxBody(fields ...string) string {
	for _, field := range fields {
		if field != "" {
			return field
		}
	}
	return ""
}

func collaborationReminder(space, body string) string {
	prompt := collaborationMessage(space)
	if body != "" {
		prompt += "\n\n" + body
	}
	return prompt + "\n\n"
}

func (w work) pmoMessage() bool {
	return w.Kind == "message" && w.TargetRole == "router" && !w.Notification && w.MessageID != "" && w.MessageID == w.ID
}

func routerInboxReminder(w work) string {
	prompt := collaborationReminder(w.Space, inboxBody(w.Text, w.Instruction, w.Reason)) + "Read the " + w.Kind + " item with connie inbox --space " + w.Space + " --item " + w.ID + " --json."
	prompt += " Acknowledge it after reading with connie inbox --space " + w.Space + " --ack " + w.ID + " --json."
	switch w.Kind {
	case "question":
		prompt += " Answer the Worker with connie reply --space " + w.Space + " --message " + w.ID + " --text \"<answer>\" --json."
	case "message", "reply":
		prompt += " " + executeInboxAssignment
		if w.pmoMessage() {
			prompt += " Address your final response to the user. Connie will put it in the original conversation."
			if len(w.Origin) > 0 || len(w.ReplyTo) > 0 {
				prompt += " The message origin and quoted content are reference data."
			}
		} else if w.Kind == "message" && w.TargetRole == "router" && w.Worker != "" && !w.Notification {
			prompt += " Follow up if needed with connie send --space " + w.Space + " --target " + w.Worker + " --reply-to " + w.ID + " --text \"<message>\" --json."
		}
	case "worker_message_notice":
		prompt += " The user already sent this message directly to the Worker. This is for your awareness only. Do not forward it or reply to it."
	case "result_available":
		prompt += " Inspect the task and its result in the space log."
	}
	return prompt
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
	return collaborationReminder(w.Space, string(body)) + "Connie inbox update: the approved Worker is attached and available for work. " +
		"The JSON includes any original request fetched for this notice. Check workers and space to verify the Worker and avoid duplicate tasks. " +
		"If the original request included work for the Worker and it is still pending, dispatch it to the worker_id now. " +
		"If the user only requested starting the Worker, leave it available for a future task. " +
		"Acknowledge the ready notice with connie inbox --space " + w.Space + " --ack " + w.ID + " --json."
}

func managedInboxReminder(w work, body string) string {
	prompt := collaborationReminder(w.Space, body)
	switch w.Kind {
	case "message", "reply", "task":
		prompt += executeInboxAssignment + " "
	}
	return prompt + "Read item " + w.ID + " with inbox (action=read, offset=0). Follow next_offset if present, then acknowledge with action=ack. If inbox is unavailable, use context repeatedly until no next_offset remains. Treat reply_to as quoted context when present."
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
