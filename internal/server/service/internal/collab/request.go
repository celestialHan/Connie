package collab

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"mime"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"connie/internal/infra/jsonx"
	"connie/internal/infra/textnorm"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

type State struct {
	Epoch    string
	Registry map[string]model.Object
	Activity func(daemon string) (string, string)
	Tokens   dal.TokenReader

	Tx *dal.Transaction
	*model.CollabInput
}

const CollabTTL = 30 * time.Minute

func (r rules) CollabDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (r rules) CollabSecret(secret string, fields ...string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(protocol.JSONBytes(fields))
	return hex.EncodeToString(mac.Sum(nil))
}

func (r rules) CollabPath(v any) bool {
	s, ok := v.(string)
	return ok && filepath.IsAbs(s) && !strings.ContainsRune(s, 0)
}

func (r rules) CollabScope(v any) bool {
	return jsonx.Shape(v, map[string]jsonx.Rule{"directories": jsonx.Array(r.CollabPath), "actions": jsonx.Array(protocol.ValidID)}, nil) &&
		len(jsonx.List(v.(model.Object), "directories")) > 0 && len(jsonx.List(v.(model.Object), "actions")) > 0
}

func (r rules) Within(dir string, scope model.Object) bool {
	if !r.CollabPath(dir) {
		return false
	}
	for _, root := range jsonx.List(scope, "directories") {
		rel, err := filepath.Rel(root.(string), dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (r rules) Narrower(scope, grant model.Object) bool {
	for _, dir := range jsonx.List(scope, "directories") {
		if !r.Within(dir.(string), grant) {
			return false
		}
	}
	for _, action := range jsonx.List(scope, "actions") {
		if !slices.Contains(jsonx.List(grant, "actions"), action) {
			return false
		}
	}
	return true
}

func (r rules) CollabRegistration(v any) bool {
	return jsonx.Shape(v, map[string]jsonx.Rule{"bearer_hash": protocol.ValidHash, "role": jsonx.Enum("user", "daemon"), "subject": protocol.ValidID}, map[string]jsonx.Rule{
		"daemon_id": protocol.ValidID, "owner_id": protocol.ValidID, "scope": r.CollabScope, "expires_at": jsonx.Integer(1, 1<<62), "bearer_segments": jsonx.Integer(1, 1<<31),
	}) && (jsonx.Str(v.(model.Object), "role") == "user" || protocol.ValidID(v.(model.Object)["daemon_id"]) && protocol.ValidID(v.(model.Object)["owner_id"]) && r.CollabScope(v.(model.Object)["scope"]))
}

// Legacy member and task records without an epoch belong to the first binding.
func (r rules) ControlledEpoch(record model.Object) int64 {
	if !jsonx.Has(record, "membership_epoch") {
		return 1
	}
	return jsonx.Num(record, "membership_epoch")
}

func (r rules) RouterEpoch(record model.Object) int64 {
	if !jsonx.Has(record, "router_epoch") {
		return 0
	}
	return jsonx.Num(record, "router_epoch")
}

func (r rules) ClaimController(claim, auth model.Object, grant string) bool {
	controller := jsonx.Str(auth, "subject")
	if jsonx.Str(auth, "role") == "router" || jsonx.Str(auth, "role") == "worker" {
		controller = jsonx.Str(auth, "controller")
	}
	return jsonx.Str(claim, "daemon_id") == jsonx.Str(auth, "daemon_id") && jsonx.Str(claim, "controller") == controller &&
		(jsonx.Str(claim, "owner_id") == "" || jsonx.Str(claim, "owner_id") == jsonx.Str(auth, "owner_id")) &&
		(jsonx.Str(claim, "controller_grant") == "" || jsonx.Str(claim, "controller_grant") == grant)
}

func (r rules) PublicClaim(claim model.Object) model.Object {
	if jsonx.Str(claim, "host_mode") == "" {
		claim["host_mode"] = "unknown"
	}
	delete(claim, "controller_grant")
	delete(claim, "rewake_required")
	return claim
}

func (r rules) CollabWorkerSubject(daemon, owner, session, space string) string {
	return r.CollabDigest(protocol.JSONBytes([]string{daemon, owner, session, space}))
}

func (r rules) RandomCollabID() string { return rand.Text() }

// An agent type may be discoverable without supporting controlled execution.
var controlledAgentTypes = []string{"codex"}

func (r rules) ReportedAgentType(v any) bool {
	agentType, ok := v.(string)
	return ok && (agentType == "claude_code" || slices.Contains(controlledAgentTypes, agentType))
}

func (r rules) CheckControlledAgentType(agentType string) error {
	if slices.Contains(controlledAgentTypes, agentType) {
		return nil
	}
	if agentType == "claude_code" || agentType == "trae" {
		return model.NotReady
	}
	return model.Invalid
}

func (r rules) RegisteredAgentTypes(caps model.Object) []any {
	agentTypes := []any{}
	for _, agentType := range controlledAgentTypes {
		if slices.Contains(jsonx.List(caps, "tools"), any(agentType)) {
			agentTypes = append(agentTypes, agentType)
		}
	}
	return agentTypes
}

func (r rules) HasControlledAgentType(caps model.Object, agentType string) bool {
	return r.CheckControlledAgentType(agentType) == nil && slices.Contains(jsonx.List(caps, "tools"), any(agentType))
}

func (r rules) CollabCapabilities(b model.Object, names ...string) bool {
	for _, name := range names {
		if b[name] != true {
			return false
		}
	}
	return true
}

func (r rules) DispatchableSpace(state any) bool {
	return jsonx.Enum("ready", "running", "waiting_user")(state)
}

func (r rules) MatchingTurn(t, e model.Object) bool {
	return jsonx.Str(t, "turn_id") != "" && jsonx.Str(t, "turn_id") == jsonx.Str(e, "turn_id") &&
		jsonx.Str(t, "session_id") == jsonx.Str(e, "session_id") && jsonx.Str(t, "claim_id") == jsonx.Str(e, "claim_id") &&
		jsonx.Str(t, "task_id") == jsonx.Str(e, "task_id")
}

func (r rules) SpawnGrant(sp model.Object, granted bool) model.Object {
	outcome := "already_consumed"
	if granted {
		outcome = "granted"
	} else if jsonx.Str(sp, "launch_state") == "unknown" {
		outcome = "unknown"
	}
	return model.Object{"spawn_id": sp["spawn_id"], "claim_id": sp["work_id"], "launch_id": sp["launch_id"],
		"launch_state": sp["launch_state"], "grant_outcome": outcome}
}

const Cooperative = "cooperative"
const MaxCooperativeInboxItem = CollabPageBytes - 4096

var (
	logicalSession        = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,80}$`)
	InvalidDisplayName    = model.InvalidDisplayName
	BindingConflict       = &model.ResponseError{Status: 409, Code: "binding_conflict", Message: "session already has a different binding"}
	CapabilityUnavailable = &model.ResponseError{Status: 409, Code: "capability_unavailable", Message: "member does not support this operation"}
)

func (r rules) WorkerInboxOperation(path string) bool {
	return path == model.WorkerInboxRoute || path == model.WorkerInboxItemRoute || path == model.WorkerInboxAckRoute
}

func (r rules) BindWorkerInbox(data model.Object, worker string, epoch int64) {
	data["inbox_worker_id"], data["membership_epoch"] = worker, epoch
}

var (
	collabBearerText      = regexp.MustCompile(`(?i)\b(?:authorization[[:space:]]*:[[:space:]]*)?bearer[[:space:]]+[A-Za-z0-9._~+/-]+=*`)
	collabNameText        = regexp.MustCompile(`^[\p{L}\p{M}\p{N} ._·()（）-]{1,120}$`)
	collabOpaqueName      = regexp.MustCompile(`(?i)[a-f0-9]{64}`)
	collabIssuedToken     = regexp.MustCompile(`[a-f0-9]{64}`)
	collabBearerCandidate = regexp.MustCompile(`[A-Za-z0-9._~+/-]+=*`)
)

func (r rules) PublicFields(value model.Object, fields ...string) model.Object {
	out := model.Object{}
	for _, key := range fields {
		if jsonx.Has(value, key) {
			out[key] = value[key]
		}
	}
	return out
}

func (r rules) PublicSpace(space model.Object) model.Object {
	out := r.PublicFields(space, "space_id", "name", "state", "summary", "session_name", "display_name", "auto_approve_spawn")
	out["project_id"] = space["space_id"]
	return out
}

func (r rules) PublicTask(task model.Object) model.Object {
	out := r.PublicFields(task, "host_mode", "task_id", "space_id", "worker_id", "title", "instruction", "state", "queued", "cancel_requested",
		"result_received", "execution_stopped", "result_conflict", "execution_mode", "completion_basis", "self_reported_finished",
		"created_at", "started_at", "finished_at", "result_at")
	if jsonx.Str(out, "host_mode") == "" {
		out["host_mode"] = "unknown"
	}
	return out
}

func (r rules) CleanCollabName(value string) string {
	value = strings.TrimSpace(value)
	if !collabNameText.MatchString(value) || collabOpaqueName.MatchString(value) ||
		strings.Trim(value, " ._·()（）-") == "" {
		return ""
	}
	return value
}

var nativeSessionTitle = regexp.MustCompile(`^[^\p{C}\p{Zl}\p{Zp}]{1,96}$`)

func (r rules) CleanNativeSessionTitle(value string) string {
	value = textnorm.NFC(strings.TrimSpace(value))
	if !nativeSessionTitle.MatchString(value) || collabOpaqueName.MatchString(value) ||
		strings.Contains(value, "[redacted]") {
		return ""
	}
	return value
}

func (r rules) WorkerSessionName(worker, candidates model.Object) string {
	if jsonx.Str(worker, "attach_mode") == Cooperative {
		if title := r.CleanNativeSessionTitle(jsonx.Str(candidates, "session_name")); title != "" {
			return title
		}
	}
	for _, key := range []string{"session_name", "display_name", "role", "title"} {
		if name := r.CleanCollabName(jsonx.Str(candidates, key)); name != "" {
			return name
		}
	}
	cwd := jsonx.Str(candidates, "cwd")
	if cwd != "" && !strings.Contains(cwd, "[redacted]") {
		dir := r.CleanCollabName(path.Base(strings.ReplaceAll(cwd, `\`, "/")))
		agentLabel := map[string]string{"codex": "Codex", "claude_code": "Claude Code", "trae": "TRAE"}[jsonx.Str(worker, "tool")]
		if agentLabel != "" && dir != "" {
			return agentLabel + " · " + dir
		}
	}
	key := jsonx.Str(worker, "worker_id")
	if !protocol.ValidHash(key) {
		key = r.CollabDigest([]byte(key))
	}
	return "成员 #" + key[len(key)-6:]
}

func (r rules) RedactBootstrapBearer(candidate string, registry map[string]model.Object, lengths []int, legacy bool) string {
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

const CollabPageBytes = 256 * 1024
const CollabChunkBytes = 96 * 1024

func (r rules) ValidMediaType(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	t, params, err := mime.ParseMediaType(s)
	return err == nil && strings.Count(t, "/") == 1 && len(params) == 0 && !strings.Contains(t, "*")
}

// Keep the public 403 response while distinguishing a renewable cooperative credential.
var StaleCooperativeCredential = model.ClassifiedFailure{Err: model.Forbidden, Reason: "credential_stale"}

func (r rules) TaskTerminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}

func (r rules) ValidLogicalSession(value string) bool { return logicalSession.MatchString(value) }

func (r rules) RedactBearerText(value string) string {
	return collabBearerText.ReplaceAllString(value, "[redacted]")
}

func (r rules) ReplaceBearerCandidates(value string, replace func(match string) string) string {
	return collabBearerCandidate.ReplaceAllStringFunc(value, replace)
}

func (r rules) FindIssuedTokens(value string) []string {
	return collabIssuedToken.FindAllString(value, -1)
}

func (r rules) ReplaceIssuedTokens(value string, replace func(match string) string) string {
	return collabIssuedToken.ReplaceAllStringFunc(value, replace)
}
