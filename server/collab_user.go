package server

import (
	"database/sql"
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
	return publicFields(task, "task_id", "space_id", "worker_id", "instruction", "state", "queued", "cancel_requested")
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
			"text", "question", "worker_id", "summary", "instruction", "reason", "task_id", "artifact_ids", "spawn_id")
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
		_, err := c.event("message:"+key, "message", space, 1, data)
		return data, err
	}

	var ownerSpace, kind string
	err := c.tx.QueryRow("SELECT space_id,kind FROM collab_event WHERE stream=? AND seq=1", "notice:"+item).Scan(&ownerSpace, &kind)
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
	_, err = c.event(stream, "reply", space, 1, data)
	return data, err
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
			const maxBearerSegments = 8
			matched := make([]bool, len(parts))
			// Match longer spans before shorter overlapping credentials.
			for width := min(maxBearerSegments, len(parts)); width >= 2; width-- {
				for start := 0; start+width <= len(parts); start++ {
					end := start + width
					if slices.Contains(matched[start:end], true) || !known(strings.Join(parts[start:end], "/")) {
						continue
					}
					parts[start] = "[redacted]"
					for i := start; i < end; i++ {
						matched[i] = true
					}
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
