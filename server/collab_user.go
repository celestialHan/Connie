package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
)

var (
	collabBearerText      = regexp.MustCompile(`(?i)\b(?:authorization[[:space:]]*:[[:space:]]*)?bearer[[:space:]]+[A-Za-z0-9._~+/-]+=*`)
	collabIssuedToken     = regexp.MustCompile(`[a-f0-9]{64}`)
	collabBearerCandidate = regexp.MustCompile(`[A-Za-z0-9._~+/-]+=*`)
)

func (c *collabCall) authorizeUserSpace(space string) error {
	var err error
	c.space, err = collabGet(c.tx, spaces, space)
	if err == notFound || err == nil && str(c.space, "owner_id") != str(c.auth, "subject") {
		return forbidden
	}
	if err != nil {
		return err
	}
	if key := c.p["task"]; key != "" {
		c.task, err = collabGet(c.tx, tasks, key)
		if err == nil && str(c.task, "space_id") != space {
			return forbidden
		}
	}
	return err
}

func publicFields(value Object, fields ...string) Object {
	out := Object{}
	for _, key := range fields {
		if has(value, key) {
			out[key] = value[key]
		}
	}
	return out
}

func publicSpace(space Object) Object {
	out := publicFields(space, "space_id", "goal", "state", "summary")
	out["project_id"] = space["space_id"]
	return out
}

func publicTask(task Object) Object {
	out := publicFields(task, "host_mode", "task_id", "space_id", "worker_id", "instruction", "state", "queued", "cancel_requested", "result_received", "execution_stopped", "result_conflict")
	if str(out, "host_mode") == "" {
		out["host_mode"] = "unknown"
	}
	return out
}

func (c *collabCall) userSpaceOperation() (Object, error) {
	space := c.p["space"]
	switch c.route.path {
	case "spaces":
		items, err := collabRows(c.tx, "SELECT data FROM collab_space WHERE json_extract(data,'$.owner_id')=? ORDER BY id", c.auth["subject"])
		for i, item := range items {
			items[i] = publicSpace(item)
		}
		return Object{"items": items}, err
	case "spaces/:space", "spaces/:space/tasks":
		items, err := collabList(c.tx, tasks, space)
		for i, item := range items {
			items[i] = publicTask(item)
		}
		if c.route.path == "spaces/:space" {
			return Object{"space": publicSpace(c.space), "tasks": items}, err
		}
		return Object{"items": items}, err
	case "spaces/:space/tasks/:task":
		key := c.p["task"]
		artifacts, err := c.spaceArtifacts(key)
		if err != nil {
			return nil, err
		}
		results, err := collabRows(c.tx, "SELECT data FROM collab_event WHERE stream=? AND kind='result' ORDER BY seq LIMIT 1", "task:"+key)
		out := Object{"task": publicTask(c.task), "artifacts": artifacts, "result": nil}
		if len(results) > 0 {
			out["result"] = publicFields(results[0], "summary", "artifact_ids")
		}
		return out, err
	case "spaces/:space/workers":
		items, err := collabList(c.tx, workers, space)
		for i, item := range items {
			items[i] = publicFields(item, "worker_id", "space_id", "tool", "state")
			if !enum("attached", "detaching", "detached")(items[i]["state"]) {
				items[i]["state"] = "unknown"
			}
			items[i]["activity_state"] = "unknown"
		}
		return Object{"workers": items}, err
	case "spaces/:space/artifacts":
		items, err := c.spaceArtifacts("")
		return Object{"artifacts": items}, err
	case "spaces/:space/log":
		return c.userLog()
	case "spaces/:space/messages", "spaces/:space/inbox/:item/replies":
		return c.userMessage()
	}
	return nil, notFound
}

func (c *collabCall) spaceArtifacts(task string) ([]Object, error) {
	query := `SELECT json_set(a.metadata,'$.published',CASE WHEN a.bytes IS NULL THEN json('false') ELSE json('true') END)
		FROM collab_artifact a JOIN collab_task t ON a.task_id=t.id WHERE json_extract(t.data,'$.space_id')=?`
	args := []any{c.p["space"]}
	if task != "" {
		query += " AND a.task_id=?"
		args = append(args, task)
	}
	return collabRows(c.tx, query+" ORDER BY a.task_id,a.id", args...)
}

func (c *collabCall) userLog() (Object, error) {
	items, err := collabRows(c.tx, `SELECT json_object('cursor',cursor,'kind',kind,'seq',seq,'data',json(data),'stream',stream)
		FROM collab_event WHERE space_id=? AND cursor>? ORDER BY cursor`, c.p["space"], c.after)
	for _, item := range items {
		data := obj(item, "data")
		// Claim and report evidence can contain arbitrary host fields.
		out := publicFields(data, "work_id", "item_id", "reply_id", "message_id", "space_id", "created_at",
			"text", "question", "worker_id", "summary", "instruction", "reason", "task_id", "artifact_ids", "spawn_id", "delivery_id", "delivery_state", "delivery_reason")
		if task := obj(data, "task"); task != nil {
			out["task"] = publicTask(task)
		}
		if stream := str(item, "stream"); strings.HasPrefix(stream, "task:") {
			out["task_id"] = strings.TrimPrefix(stream, "task:")
		}
		item["data"] = out
		delete(item, "stream")
	}
	return Object{"items": items}, err
}

func (c *collabCall) userMessage() (Object, error) {
	if !shape(c.body, map[string]rule{"request_id": id, "text": text}, nil) {
		return nil, invalid
	}
	space, item := c.p["space"], c.p["item"]
	data := Object{"space_id": space, "text": c.body["text"], "created_at": c.now}
	if item == "" {
		if str(c.space, "state") == "finished" {
			return nil, conflict
		}
		key := randomCollabID()
		data["message_id"], data["kind"] = key, "message"
		c.prepareDelivery(data, key, "router")
		_, err := c.event("message:"+key, "message", space, 1, data)
		return publicFields(data, "space_id", "text", "created_at", "message_id", "reply_id", "item_id", "kind", "delivery_id", "delivery_state"), err
	}

	var ownerSpace, kind, source string
	err := c.tx.QueryRow("SELECT space_id,kind,data FROM collab_event WHERE stream=? AND seq=1", "notice:"+item).Scan(&ownerSpace, &kind, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	if ownerSpace != space {
		return nil, forbidden
	}
	if !enum("question", "decision")(kind) || str(c.space, "state") == "finished" {
		return nil, conflict
	}
	stream := "reply:" + item
	var replied bool
	if err := c.tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_event WHERE stream=?)", stream).Scan(&replied); err != nil {
		return nil, err
	}
	if replied {
		return nil, conflict
	}
	data["item_id"], data["reply_id"], data["kind"] = item, randomCollabID(), "reply"
	if kind == "question" {
		question, err := collabObject([]byte(source))
		if err != nil {
			return nil, err
		}
		c.prepareDelivery(data, str(data, "reply_id"), "worker")
		data["worker_id"] = question["worker_id"]
	} else {
		c.prepareDelivery(data, str(data, "reply_id"), "router")
	}
	_, err = c.event(stream, "reply", space, 1, data)
	return publicFields(data, "space_id", "text", "created_at", "message_id", "reply_id", "item_id", "kind", "delivery_id", "delivery_state"), err
}

// Redact only the outgoing user projection. Stored events and role responses
// retain their original content, and binding hashes and identifiers are untouched.
func (c *collabCall) redactUserResponse(result Object) error {
	cache := map[string]bool{}
	var lookupErr error
	known := func(candidate string) bool {
		digest := collabDigest([]byte(candidate))
		if value, ok := cache[digest]; ok {
			return value
		}
		found := c.s.config.collab[digest] != nil
		if !found && lookupErr == nil && len(candidate) == 64 && collabIssuedToken.MatchString(candidate) {
			lookupErr = c.tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_token WHERE id=?)", digest).Scan(&found)
		}
		cache[digest] = found
		return found
	}
	redact := func(value string) string {
		value = collabBearerText.ReplaceAllString(value, "[redacted]")
		value = collabIssuedToken.ReplaceAllStringFunc(value, func(candidate string) string {
			if known(candidate) {
				return "[redacted]"
			}
			return candidate
		})
		return collabBearerCandidate.ReplaceAllStringFunc(value, func(candidate string) string {
			// A registered bearer can itself contain slashes. Check the full
			// candidate before treating slashes as path separators.
			if known(candidate) {
				return "[redacted]"
			}
			parts := strings.Split(candidate, "/")
			type span struct{ start, end int }
			var matches []span
			// Extend each prefix hash in place. Only retain registered matches.
			for start, part := range parts[:len(parts)-1] {
				h := sha256.New()
				_, _ = h.Write([]byte(part))
				for end := start + 1; end < len(parts); end++ {
					_, _ = h.Write([]byte{'/'})
					_, _ = h.Write([]byte(parts[end]))
					var sum [sha256.Size]byte
					if c.s.config.collab[hex.EncodeToString(h.Sum(sum[:0]))] != nil {
						matches = append(matches, span{start, end + 1})
					}
				}
			}
			slices.SortStableFunc(matches, func(a, b span) int { return (b.end - b.start) - (a.end - a.start) })
			matched := make([]bool, len(parts))
			for _, match := range matches {
				if slices.Contains(matched[match.start:match.end], true) {
					continue
				}
				parts[match.start] = "[redacted]"
				for i := match.start; i < match.end; i++ {
					matched[i] = true
				}
			}
			out := parts[:0]
			for i, part := range parts {
				if matched[i] {
					if part == "[redacted]" {
						out = append(out, part)
					}
					continue
				}
				if part != "" && known(part) {
					part = "[redacted]"
				} else if trimmed := strings.Trim(part, "."); trimmed != part && trimmed != "" && known(trimmed) {
					part = strings.Replace(part, trimmed, "[redacted]", 1)
				}
				out = append(out, part)
			}
			return strings.Join(out, "/")
		})
	}
	var visit func(any)
	visit = func(value any) {
		switch value := value.(type) {
		case Object:
			for key, item := range value {
				switch key {
				case "goal", "summary", "question", "instruction", "reason", "text", "cwd", "role":
					if field, ok := item.(string); ok {
						value[key] = redact(field)
					}
				default:
					visit(item)
				}
			}
		case []Object:
			for _, item := range value {
				visit(item)
			}
		case []any:
			for _, item := range value {
				visit(item)
			}
		}
	}
	visit(result)
	return lookupErr
}

func (c *collabCall) prepareDelivery(data Object, key, target string) {
	data["work_id"], data["delivery_id"], data["daemon_id"] = key, key, c.space["daemon_id"]
	data["target_role"], data["delivery_state"] = target, "queued"
}

func (c *collabCall) deliveryReceipt() (Object, error) {
	b := c.body
	if !shape(b, map[string]rule{"request_id": id, "work_id": id,
		"delivery_state": enum("delivered", "unsupported", "failed", "unknown")},
		map[string]rule{"delivery_reason": enum("host_unavailable", "host_rejected", "host_unconfirmed", "target_stopped"),
			"receipt_id": id, "session_id": id, "turn_id": id, "claim_id": id}) {
		return nil, invalid
	}
	if b["delivery_state"] == "delivered" && (!id(b["receipt_id"]) || !id(b["session_id"])) ||
		b["delivery_state"] != "delivered" && !has(b, "delivery_reason") {
		return nil, invalid
	}
	var raw string
	err := c.tx.QueryRow(`SELECT e.data FROM collab_event e JOIN collab_space s ON s.id=e.space_id
  WHERE json_extract(e.data,'$.work_id')=? AND json_extract(e.data,'$.daemon_id')=?
  AND json_extract(s.data,'$.owner_id')=? AND e.kind IN ('message','reply','steer','result_available','wake')`,
		b["work_id"], c.auth["daemon_id"], c.auth["owner_id"]).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	work, err := collabObject([]byte(raw))
	if err != nil {
		return nil, err
	}
	space, err := collabGet(c.tx, spaces, str(work, "space_id"))
	if err != nil {
		return nil, err
	}
	if !narrower(obj(space, "scope"), obj(c.auth, "scope")) {
		return nil, forbidden
	}
	if b["delivery_state"] == "delivered" {
		if err := c.verifyDeliveryTarget(work, b); err != nil {
			return nil, err
		}
	}
	data := publicFields(b, "work_id", "delivery_state", "delivery_reason", "receipt_id", "session_id", "turn_id")
	data["delivery_id"], data["space_id"], data["created_at"] = b["work_id"], work["space_id"], c.now
	for _, key := range []string{"message_id", "reply_id", "item_id", "task_id"} {
		if has(work, key) {
			data[key] = work[key]
		}
	}
	_, err = c.event("delivery:"+str(b, "work_id"), "delivery_receipt", str(work, "space_id"), 0, data)
	return Object{"work_id": b["work_id"]}, err
}

func (c *collabCall) routerReply() (Object, error) {
	if !shape(c.body, map[string]rule{"request_id": id, "text": text}, nil) {
		return nil, invalid
	}
	space, item := c.p["space"], c.p["item"]
	var owner string
	err := c.tx.QueryRow("SELECT space_id FROM collab_event WHERE stream=? AND seq=1 AND kind='message'", "message:"+item).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	if owner != space {
		return nil, forbidden
	}
	data := Object{"space_id": space, "item_id": item, "reply_id": randomCollabID(), "kind": "reply", "text": c.body["text"], "created_at": c.now}
	_, err = c.event("router-reply:"+item, "reply", space, 1, data)
	return data, err
}

func (c *collabCall) verifyDeliveryTarget(work, receipt Object) error {
	session := receipt["session_id"]
	switch {
	case work["kind"] == "steer":
		task, err := collabGet(c.tx, tasks, str(work, "task_id"))
		if err != nil {
			return err
		}
		if session != task["session_id"] || !id(receipt["turn_id"]) || receipt["turn_id"] != task["turn_id"] {
			return conflict
		}
	case work["target_role"] == "worker":
		worker, err := collabGet(c.tx, workers, str(work, "worker_id"))
		if err != nil {
			return err
		}
		if session != worker["session_id"] || worker["space_id"] != work["space_id"] {
			return conflict
		}
	default:
		router, err := collabGet(c.tx, claims, str(receipt, "claim_id"))
		if err != nil {
			return err
		}
		if router["kind"] != "wake" || !c.controlsClaim(router) || session != router["session_id"] || router["space_id"] != work["space_id"] {
			return conflict
		}
	}
	return nil
}
