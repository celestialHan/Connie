package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	collabBearerText      = regexp.MustCompile(`(?i)\b(?:authorization[[:space:]]*:[[:space:]]*)?bearer[[:space:]]+[A-Za-z0-9._~+/-]+=*`)
	collabNameText        = regexp.MustCompile(`^[\p{L}\p{M}\p{N} ._·()（）-]{1,120}$`)
	collabOpaqueName      = regexp.MustCompile(`(?i)[a-f0-9]{64}`)
	collabIssuedToken     = regexp.MustCompile(`[a-f0-9]{64}`)
	collabBearerCandidate = regexp.MustCompile(`[A-Za-z0-9._~+/-]+=*`)
)

const deleteSpaceRoute = "spaces/:space/delete"

func (c *collabCall) authorizeUserSpace(space string) error {
	var err error
	if c.route.path == deleteSpaceRoute {
		// The owner can retry a deletion after losing the response.
		c.space, err = collabRecord(c.tx, spaces, space)
	} else {
		c.space, err = collabGet(c.tx, spaces, space)
	}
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

func (c *collabCall) userDaemonBinding(owner string) (Object, error) {
	var binding Object
	var key string
	for _, grant := range c.s.config.collab {
		if str(grant, "role") != "daemon" || str(grant, "owner_id") != owner ||
			has(grant, "expires_at") && num(grant, "expires_at") <= c.now {
			continue
		}
		// jsonBytes serializes object keys deterministically and preserves array order.
		candidate := string(jsonBytes([]any{grant["daemon_id"], grant["scope"]}))
		if binding != nil && candidate != key {
			return nil, notReady
		}
		binding, key = grant, candidate
	}
	if binding == nil {
		return nil, notReady
	}
	return binding, nil
}

func publicTask(task Object) Object {
	out := publicFields(task, "host_mode", "task_id", "space_id", "worker_id", "title", "instruction", "state", "queued", "cancel_requested",
		"result_received", "execution_stopped", "result_conflict", "execution_mode", "completion_basis", "self_reported_finished",
		"created_at", "started_at", "finished_at", "result_at")
	if str(out, "host_mode") == "" {
		out["host_mode"] = "unknown"
	}
	return out
}

func (c *collabCall) userSpaceOperation() (Object, error) {
	space := c.p["space"]
	switch c.route.path {
	case "spaces":
		if c.route.method == "POST" {
			value, err := c.createSpace()
			if err != nil {
				return nil, err
			}
			return publicSpace(value), nil
		}
		items, err := collabRows(c.tx, `SELECT data FROM collab_space
			WHERE json_extract(data,'$.owner_id')=? AND json_extract(data,'$.deleted_at') IS NULL ORDER BY id`, c.auth["subject"])
		for i, item := range items {
			items[i] = publicSpace(item)
		}
		return Object{"items": items}, err
	case deleteSpaceRoute:
		return c.deleteSpace()
	case spaceIMRoute:
		return c.spaceIM()
	case "spaces/:space", "spaces/:space/tasks":
		items, err := collabList(c.tx, tasks, space)
		for i, item := range items {
			items[i] = publicTask(item)
		}
		if c.route.path == "spaces/:space" {
			activity := "offline"
			if dispatchableSpace(c.space["state"]) {
				router, err := c.latestRouterClaim(space)
				if err != nil {
					return nil, err
				}
				if str(router, "state") == "started" && id(router["session_id"]) {
					activity, _ = c.s.collabHub.activity(str(router, "daemon_id"), c.s.now)
				}
			}
			return Object{"space": publicSpace(c.space), "tasks": items, "router_activity_state": activity}, nil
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
		return c.userWorkers(space)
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

func (c *collabCall) deleteSpace() (Object, error) {
	if !shape(c.body, map[string]rule{"request_id": id}, nil) {
		return nil, invalid
	}
	space := c.p["space"]
	response := Object{"space_id": space, "deleted": true}
	if has(c.space, "deleted_at") {
		return response, nil
	}
	active, err := c.inFlight("")
	if err != nil {
		return nil, err
	}
	var launching bool
	if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_spawn WHERE json_extract(data,'$.space_id')=?
		AND (json_extract(data,'$.launch_state') IN ('claimed','unknown')
			OR (json_extract(data,'$.launch_state')='started' AND COALESCE(json_extract(data,'$.worker_id'),'')='')))`, space).Scan(&launching); err != nil {
		return nil, err
	}
	if active != 0 || launching {
		return nil, notReady
	}
	c.space["deleted_at"] = c.now
	if err := c.saveSpace("finished"); err != nil {
		return nil, err
	}
	if _, err := c.tx.Exec(`DELETE FROM collab_space_im WHERE space_id=?`, space); err != nil {
		return nil, err
	}
	if _, err := c.tx.Exec(`UPDATE collab_claim SET data=json_set(data,'$.state','completed')
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state') NOT IN ('completed','failed')`, space); err != nil {
		return nil, err
	}
	if _, err := c.tx.Exec(`UPDATE collab_worker SET data=json_set(data,'$.state','detached')
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')!='detached'`, space); err != nil {
		return nil, err
	}
	_, err = c.tx.Exec(`UPDATE collab_spawn SET data=json_set(data,'$.state','rejected')
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.launch_state')='not_started'
		AND json_extract(data,'$.state') IN ('pending','approved')`, space)
	return response, err
}

// Keep candidate text within the authorized space. Choose the newest bound
// role, then prefer a running task title over a queued one.
func (c *collabCall) userWorkers(space string) (Object, error) {
	workers, err := collabRows(c.tx, `SELECT json_set(w.data,
		'$.role', (SELECT json_extract(s.data,'$.role') FROM collab_spawn s
			WHERE json_extract(s.data,'$.space_id')=? AND json_extract(s.data,'$.worker_id')=w.id
			ORDER BY json_extract(s.data,'$.expires_at') DESC, s.id LIMIT 1),
		'$.title', (SELECT json_extract(t.data,'$.title') FROM collab_task t
			WHERE json_extract(t.data,'$.space_id')=? AND json_extract(t.data,'$.worker_id')=w.id
			AND json_extract(t.data,'$.state') IN ('running','accepted','unknown')
			AND json_type(t.data,'$.title')='text'
			ORDER BY CASE json_extract(t.data,'$.state') WHEN 'running' THEN 0 WHEN 'accepted' THEN 1 ELSE 2 END,
			t.id LIMIT 1))
		FROM collab_worker w WHERE json_extract(w.data,'$.space_id')=? ORDER BY w.id`, space, space, space)
	if err != nil {
		return nil, err
	}
	candidates := make([]Object, 0, len(workers))
	for _, worker := range workers {
		candidates = append(candidates, publicFields(worker, "session_name", "display_name", "role", "title", "cwd"))
	}
	// Check credentials against the full path before taking its basename.
	if err := c.redactUserText(context.Background(), Object{"names": candidates}, c.tx.QueryContext); err != nil {
		return nil, err
	}
	for i, worker := range workers {
		out := publicFields(worker, "worker_id", "space_id", "tool", "state", "attach_mode", "last_seen_at")
		out["session_name"] = workerSessionName(worker, candidates[i])
		out["display_name"] = out["session_name"]
		if !enum("attached", "detaching", "detached")(out["state"]) {
			out["state"] = "unknown"
		}
		out["activity_state"] = "offline"
		if enum("attached", "detaching")(out["state"]) {
			state, reason := c.s.collabHub.activity(str(worker, "daemon_id"), c.s.now)
			out["activity_state"] = state
			if reason != "" {
				out["activity_reason"] = reason
			}
		}
		workers[i] = out
	}
	return Object{"workers": workers}, nil
}

func cleanCollabName(value string) string {
	value = strings.TrimSpace(value)
	if !collabNameText.MatchString(value) || collabOpaqueName.MatchString(value) ||
		strings.Trim(value, " ._·()（）-") == "" {
		return ""
	}
	return value
}

func workerSessionName(worker, candidates Object) string {
	for _, key := range []string{"session_name", "display_name", "role", "title"} {
		if name := cleanCollabName(str(candidates, key)); name != "" {
			return name
		}
	}
	cwd := str(candidates, "cwd")
	if cwd != "" && !strings.Contains(cwd, "[redacted]") {
		dir := cleanCollabName(path.Base(strings.ReplaceAll(cwd, `\`, "/")))
		tool := map[string]string{"codex": "Codex", "claude_code": "Claude Code"}[str(worker, "tool")]
		if tool != "" && dir != "" {
			return tool + " · " + dir
		}
	}
	key := str(worker, "worker_id")
	if !hash(key) {
		key = collabDigest([]byte(key))
	}
	return "成员 #" + key[len(key)-6:]
}

func (c *collabCall) safeCollabName(value string) (string, error) {
	if value = cleanCollabName(value); value == "" {
		return "", nil
	}
	candidate := Object{"session_name": value}
	err := c.redactUserText(context.Background(), candidate, c.tx.QueryContext)
	return cleanCollabName(str(candidate, "session_name")), err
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
	// Project the first verified host launch for each spawn claim. Binding and
	// retries can follow it without adding a second announcement.
	items, err := collabRows(c.tx, `SELECT json_object('cursor',e.cursor,'kind',e.kind,'seq',e.seq,'data',json(`+cooperativeDeliveryData+`),
		'stream',e.stream,'worker_launch',json((SELECT json_object('spawn_id',s.id,'session_name',json_extract(s.data,'$.role'))
			FROM collab_claim cl JOIN collab_spawn s ON s.id=json_extract(cl.data,'$.spawn_id')
			WHERE e.kind IN ('started','bound') AND e.stream LIKE 'claim:%'
			AND cl.id=substr(e.stream,7) AND json_extract(cl.data,'$.kind')='spawn'
			AND json_extract(s.data,'$.space_id')=e.space_id
			AND e.seq=(SELECT min(launch.seq) FROM collab_event launch WHERE launch.stream=e.stream AND launch.kind IN ('started','bound')))))
		FROM collab_event AS e WHERE e.space_id=? AND e.cursor>? ORDER BY e.cursor LIMIT ?`, c.p["space"], c.after, c.logPageLimit())
	for _, item := range items {
		data := obj(item, "data")
		// Claim and report evidence can contain arbitrary host fields.
		out := publicFields(data, "work_id", "item_id", "reply_id", "message_id", "space_id", "created_at",
			"text", "question", "worker_id", "summary", "instruction", "reason", "task_id", "artifact_ids", "spawn_id", "delivery_id", "delivery_state", "delivery_reason", "outcome")
		if task := obj(data, "task"); task != nil {
			out["task"] = publicTask(task)
		}
		if stream := str(item, "stream"); strings.HasPrefix(stream, "task:") {
			out["task_id"] = strings.TrimPrefix(stream, "task:")
		}
		if launch := obj(item, "worker_launch"); launch != nil {
			out["spawn_id"] = launch["spawn_id"]
			if name := cleanCollabName(str(launch, "session_name")); name != "" {
				out["session_name"] = name
			}
		}
		item["data"] = out
		delete(item, "stream")
		delete(item, "worker_launch")
	}
	return Object{"items": items}, err
}

func (c *collabCall) userMessage() (Object, error) {
	space, item := c.p["space"], c.p["item"]
	var optional map[string]rule
	if item == "" {
		optional = map[string]rule{"origin": validFeishuMessageOrigin}
	}
	if !shape(c.body, map[string]rule{"request_id": id, "text": text}, optional) {
		return nil, invalid
	}
	data := Object{"space_id": space, "text": c.body["text"], "created_at": c.now}
	if item == "" {
		if origin := obj(c.body, "origin"); origin != nil {
			data["origin"] = origin
		}
		if str(c.space, "state") == "finished" {
			return nil, conflict
		}
		if c.userCreatedSpace() && enum("awaiting_attach", "ready")(c.space["state"]) {
			if str(c.space, "state") == "awaiting_attach" {
				if err := c.saveSpace("ready"); err != nil {
					return nil, err
				}
			}
			if err := c.queueIdleRouterWake(); err != nil {
				return nil, err
			}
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
		if has(question, "question_epoch") {
			data["work_id"], data["cooperative_worker_id"], data["membership_epoch"] = data["reply_id"], question["worker_id"], question["question_epoch"]
			data["delivery_state"] = "queued"
			if len(jsonBytes(data)) > maxCooperativeInboxItem {
				return nil, tooLarge
			}
		} else {
			c.prepareDelivery(data, str(data, "reply_id"), "worker")
		}
		data["worker_id"] = question["worker_id"]
	} else {
		c.prepareDelivery(data, str(data, "reply_id"), "router")
	}
	_, err = c.event(stream, "reply", space, 1, data)
	return publicFields(data, "space_id", "text", "created_at", "message_id", "reply_id", "item_id", "kind", "delivery_id", "delivery_state"), err
}

// Redact only the outgoing user projection. Stored events and role responses
// retain their original content, and binding hashes and identifiers are untouched.
func (c *collabCall) redactUserResponse(ctx context.Context, result Object) error {
	return c.redactUserText(ctx, result, c.s.db.QueryContext)
}

func (c *collabCall) redactUserText(ctx context.Context, result Object, query func(context.Context, string, ...any) (*sql.Rows, error)) error {
	registry := c.s.config.collab
	var lengths []int
	legacy := false
	for _, registration := range registry {
		var count int
		if has(registration, "bearer_segments") {
			count = int(num(registration, "bearer_segments"))
		}
		legacy = legacy || count == 0
		if count > 1 && !slices.Contains(lengths, count) {
			lengths = append(lengths, count)
		}
	}
	issued := map[string]bool{}
	redact := func(value string) string {
		value = collabBearerText.ReplaceAllString(value, "[redacted]")
		value = collabBearerCandidate.ReplaceAllStringFunc(value, func(candidate string) string {
			return redactBootstrapBearer(candidate, registry, lengths, legacy)
		})
		for _, candidate := range collabIssuedToken.FindAllString(value, -1) {
			issued[collabDigest([]byte(candidate))] = false
		}
		return value
	}
	var visit func(any)
	visit = func(value any) {
		switch value := value.(type) {
		case Object:
			for key, item := range value {
				switch key {
				case "goal", "summary", "question", "instruction", "reason", "text", "cwd", "role", "session_name", "display_name", "title":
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
	if len(issued) == 0 {
		return nil
	}
	digests := make([]string, 0, len(issued))
	for digest := range issued {
		digests = append(digests, digest)
	}
	// Probe only the candidate digests, using the token table's primary key.
	rows, err := query(ctx, `SELECT token.id FROM json_each(?) AS candidate
		CROSS JOIN collab_token AS token ON token.id = candidate.value`, string(jsonBytes(digests)))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return err
		}
		issued[digest] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	redact = func(value string) string {
		return collabIssuedToken.ReplaceAllStringFunc(value, func(candidate string) string {
			if issued[collabDigest([]byte(candidate))] {
				return "[redacted]"
			}
			return candidate
		})
	}
	visit(result)
	return nil
}

func redactBootstrapBearer(candidate string, registry map[string]Object, lengths []int, legacy bool) string {
	knownDigest := func(digest []byte) bool {
		var encoded [sha256.Size * 2]byte
		hex.Encode(encoded[:], digest)
		return registry[string(encoded[:])] != nil
	}
	known := func(value string) bool {
		digest := sha256.Sum256([]byte(value))
		return knownDigest(digest[:])
	}
	if len(registry) == 0 {
		return candidate
	}
	if known(candidate) {
		return "[redacted]"
	}
	type span struct{ start, end, segments int }
	var matches []span
	// Store the byte offset of each segment so each registered span can
	// be checked directly without joining or hashing intervening prefixes.
	offsets := []int{0}
	for i := range len(candidate) {
		if candidate[i] == '/' {
			offsets = append(offsets, i+1)
		}
	}
	offsets = append(offsets, len(candidate)+1)
	for i, start := range offsets[:len(offsets)-1] {
		check := func(end, segments int) {
			value := candidate[start:end]
			if known(value) {
				matches = append(matches, span{start, end, segments})
				return
			}
			// Other sentence punctuation is already outside the bearer regex.
			trimmed := strings.Trim(value, ".")
			if trimmed != value && trimmed != "" && known(trimmed) {
				left := len(value) - len(strings.TrimLeft(value, "."))
				matches = append(matches, span{start + left, start + left + len(trimmed), segments})
			}
		}
		end := offsets[i+1] - 1
		if end > start {
			check(end, 1)
		}
		if legacy {
			// Digest-only legacy registrations have no segment metadata.
			// Extend prefix hashes in memory after the business transaction.
			left := len(candidate[start:end]) - len(strings.TrimLeft(candidate[start:end], "."))
			h, trimmed := sha256.New(), sha256.New()
			_, _ = h.Write([]byte(candidate[start:end]))
			_, _ = trimmed.Write([]byte(candidate[start+left : end]))
			for j, next := range offsets[i+2:] {
				segment := candidate[end : next-1]
				prefix := strings.TrimRight(segment, ".")
				_, _ = trimmed.Write([]byte(prefix))
				_, _ = h.Write([]byte(segment))
				end = next - 1
				var sum [sha256.Size]byte
				if knownDigest(h.Sum(sum[:0])) {
					matches = append(matches, span{start, end, j + 2})
				} else if (left > 0 || len(prefix) != len(segment)) && knownDigest(trimmed.Sum(sum[:0])) {
					matches = append(matches, span{start + left, end - len(segment) + len(prefix), j + 2})
				}
				_, _ = trimmed.Write([]byte(segment[len(prefix):]))
			}
			continue
		}
		for _, count := range lengths {
			if count < len(offsets)-i {
				end := offsets[i+count] - 1
				check(end, count)
			}
		}
	}
	if len(matches) == 0 {
		return candidate
	}
	slices.SortStableFunc(matches, func(a, b span) int { return b.segments - a.segments })
	covered := make([]bool, len(candidate))
	for _, match := range matches {
		if slices.Contains(covered[match.start:match.end], true) {
			continue
		}
		for i := match.start; i < match.end; i++ {
			covered[i] = true
		}
	}
	var out strings.Builder
	for i := 0; i < len(candidate); {
		if !covered[i] {
			out.WriteByte(candidate[i])
			i++
			continue
		}
		out.WriteString("[redacted]")
		for i < len(candidate) && covered[i] {
			i++
		}
	}
	return out.String()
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
  AND json_extract(s.data,'$.owner_id')=? AND e.kind IN ('message','reply','steer','result_available','wake','question')
  AND json_extract(e.data,'$.cooperative_worker_id') IS NULL
  AND (e.kind!='question' OR json_extract(e.data,'$.question_epoch') IS NOT NULL)`,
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
	outcome := str(c.body, "outcome")
	if !shape(c.body, map[string]rule{"request_id": id, "text": text}, nil) &&
		!shape(c.body, map[string]rule{"request_id": id, "outcome": enum("failed", "cancelled", "no_answer")}, nil) {
		return nil, invalid
	}
	space, item := c.p["space"], c.p["item"]
	question, err := c.workItem(item)
	if err != nil && err != notFound {
		return nil, err
	}
	if question["kind"] == "question" && has(question, "question_epoch") {
		if outcome != "" {
			return nil, invalid
		}
		if question["space_id"] != space {
			return nil, forbidden
		}
		worker, err := collabGet(c.tx, workers, str(question, "worker_id"))
		if err != nil && err != notFound {
			return nil, err
		}
		if worker["space_id"] != space || worker["attach_mode"] != cooperative ||
			!enum("attached", "detaching")(worker["state"]) || num(worker, "membership_epoch") != num(question, "question_epoch") {
			return nil, notReady
		}
		data := Object{"item_id": item, "text": c.body["text"], "cooperative_worker_id": question["worker_id"],
			"membership_epoch": question["question_epoch"], "delivery_state": "queued"}
		out, err := c.notice("reply", data)
		if err != nil {
			return nil, err
		}
		_, err = c.event("cooperative-reply:"+item, "reply_binding", space, 1, Object{"work_id": out["work_id"]})
		return out, err
	}
	var owner, channel string
	err = c.tx.QueryRow(`SELECT space_id,coalesce(json_extract(data,'$.origin.channel'),'') FROM collab_event
		WHERE stream=? AND seq=1 AND kind='message'`, "message:"+item).Scan(&owner, &channel)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	if owner != space {
		return nil, forbidden
	}
	if outcome != "" && channel != "feishu" {
		return nil, invalid
	}
	var replied bool
	if err := c.tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_event WHERE stream=? AND seq=1)", "router-reply:"+item).Scan(&replied); err != nil {
		return nil, err
	}
	if replied {
		return nil, eventConflict
	}
	if outcome != "" {
		data := Object{"space_id": space, "item_id": item, "outcome": outcome, "created_at": c.now}
		_, err = c.event("router-reply:"+item, "router_reply_closed", space, 1, data)
		return data, err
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
