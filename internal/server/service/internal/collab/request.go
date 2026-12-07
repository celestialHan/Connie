package collab

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"mime"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"connie/internal/pkg/textnorm"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

type State struct {
	Routes       []model.Route
	Epoch        string
	Registry     map[string]Object
	Activity     func(daemon string) (string, string)
	QueryContext func(ctx context.Context, query string, args ...any) (*sql.Rows, error)

	WakeupEnabled            bool
	WakeupDeclaration        *bool
	RestoreWakeupDeclaration bool
	WakeupTargets            map[string]struct{}

	Tx *sql.Tx
	*model.CollabInput
}

func (s *State) MarkWorkAvailable(daemon string) {
	if daemon == "" || !s.WakeupEnabled {
		return
	}
	if s.WakeupTargets == nil {
		s.WakeupTargets = make(map[string]struct{})
	}
	s.WakeupTargets[daemon] = struct{}{}
}

// MarkQueuedTasks targets a space or a newly released Worker within it.
func (s *State) MarkQueuedTasks(worker string) {
	if !s.WakeupEnabled || !wirejson.Enum("ready", "running")(s.Space["state"]) {
		return
	}
	var pending bool
	if err := dal.HasQueuedControlledTask(s.Tx, wirejson.Str(s.Space, "space_id"), worker).Scan(&pending); err == nil && pending {
		s.MarkWorkAvailable(wirejson.Str(s.Space, "daemon_id"))
	}
}

type Object = model.Object

const CollabTTL = 30 * time.Minute

func CollabDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func CollabSecret(secret string, fields ...string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(wirejson.JSONBytes(fields))
	return hex.EncodeToString(mac.Sum(nil))
}

func CollabPath(v any) bool {
	s, ok := v.(string)
	return ok && filepath.IsAbs(s) && !strings.ContainsRune(s, 0)
}

func CollabScope(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"directories": wirejson.Array(CollabPath), "actions": wirejson.Array(wirejson.ID)}, nil) &&
		len(wirejson.List(v.(Object), "directories")) > 0 && len(wirejson.List(v.(Object), "actions")) > 0
}

func Within(dir string, scope Object) bool {
	if !CollabPath(dir) {
		return false
	}
	for _, root := range wirejson.List(scope, "directories") {
		rel, err := filepath.Rel(root.(string), dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func Narrower(scope, grant Object) bool {
	for _, dir := range wirejson.List(scope, "directories") {
		if !Within(dir.(string), grant) {
			return false
		}
	}
	for _, action := range wirejson.List(scope, "actions") {
		if !slices.Contains(wirejson.List(grant, "actions"), action) {
			return false
		}
	}
	return true
}

func CollabRegistration(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"bearer_hash": wirejson.Hash, "role": wirejson.Enum("user", "daemon"), "subject": wirejson.ID}, map[string]wirejson.Rule{
		"daemon_id": wirejson.ID, "owner_id": wirejson.ID, "scope": CollabScope, "expires_at": wirejson.Integer(1, 1<<62), "bearer_segments": wirejson.Integer(1, 1<<31),
	}) && (wirejson.Str(v.(Object), "role") == "user" || wirejson.ID(v.(Object)["daemon_id"]) && wirejson.ID(v.(Object)["owner_id"]) && CollabScope(v.(Object)["scope"]))
}

// Legacy member and task records without an epoch belong to the first binding.
func ControlledEpoch(record Object) int64 {
	if !wirejson.Has(record, "membership_epoch") {
		return 1
	}
	return wirejson.Num(record, "membership_epoch")
}

func RouterEpoch(record Object) int64 {
	if !wirejson.Has(record, "router_epoch") {
		return 0
	}
	return wirejson.Num(record, "router_epoch")
}

func ClaimController(claim, auth Object, grant string) bool {
	controller := wirejson.Str(auth, "subject")
	if wirejson.Str(auth, "role") == "router" || wirejson.Str(auth, "role") == "worker" {
		controller = wirejson.Str(auth, "controller")
	}
	return wirejson.Str(claim, "daemon_id") == wirejson.Str(auth, "daemon_id") && wirejson.Str(claim, "controller") == controller &&
		(wirejson.Str(claim, "owner_id") == "" || wirejson.Str(claim, "owner_id") == wirejson.Str(auth, "owner_id")) &&
		(wirejson.Str(claim, "controller_grant") == "" || wirejson.Str(claim, "controller_grant") == grant)
}

func PublicClaim(claim Object) Object {
	if wirejson.Str(claim, "host_mode") == "" {
		claim["host_mode"] = "unknown"
	}
	delete(claim, "controller_grant")
	delete(claim, "rewake_required")
	return claim
}

func CollabWorkerSubject(daemon, owner, session, space string) string {
	return CollabDigest(wirejson.JSONBytes([]string{daemon, owner, session, space}))
}

func RandomCollabID() string { return rand.Text() }

func CollabCapabilities(b Object, names ...string) bool {
	for _, name := range names {
		if b[name] != true {
			return false
		}
	}
	return true
}

func DispatchableSpace(state any) bool {
	return wirejson.Enum("ready", "running", "waiting_user")(state)
}

func MatchingTurn(t, e Object) bool {
	return wirejson.Str(t, "turn_id") != "" && wirejson.Str(t, "turn_id") == wirejson.Str(e, "turn_id") &&
		wirejson.Str(t, "session_id") == wirejson.Str(e, "session_id") && wirejson.Str(t, "claim_id") == wirejson.Str(e, "claim_id") &&
		wirejson.Str(t, "task_id") == wirejson.Str(e, "task_id")
}

func SpawnGrant(sp Object, granted bool) Object {
	outcome := "already_consumed"
	if granted {
		outcome = "granted"
	} else if wirejson.Str(sp, "launch_state") == "unknown" {
		outcome = "unknown"
	}
	return Object{"spawn_id": sp["spawn_id"], "claim_id": sp["work_id"], "launch_id": sp["launch_id"],
		"launch_state": sp["launch_state"], "grant_outcome": outcome}
}

const Cooperative = "cooperative"
const MaxCooperativeInboxItem = CollabPageBytes - 4096

var (
	LogicalSession        = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,80}$`)
	InvalidDisplayName    = model.InvalidDisplayName
	BindingConflict       = &model.ResponseError{Status: 409, Code: "binding_conflict", Message: "session already has a different binding"}
	CapabilityUnavailable = &model.ResponseError{Status: 409, Code: "capability_unavailable", Message: "member does not support this operation"}
)

func WorkerInboxOperation(path string) bool {
	return path == model.WorkerInboxRoute || path == model.WorkerInboxItemRoute || path == model.WorkerInboxAckRoute
}

func BindWorkerInbox(data Object, worker string, epoch int64) {
	data["inbox_worker_id"], data["membership_epoch"] = worker, epoch
}

var (
	CollabBearerText      = regexp.MustCompile(`(?i)\b(?:authorization[[:space:]]*:[[:space:]]*)?bearer[[:space:]]+[A-Za-z0-9._~+/-]+=*`)
	CollabNameText        = regexp.MustCompile(`^[\p{L}\p{M}\p{N} ._·()（）-]{1,120}$`)
	CollabOpaqueName      = regexp.MustCompile(`(?i)[a-f0-9]{64}`)
	CollabIssuedToken     = regexp.MustCompile(`[a-f0-9]{64}`)
	CollabBearerCandidate = regexp.MustCompile(`[A-Za-z0-9._~+/-]+=*`)
)

func PublicFields(value Object, fields ...string) Object {
	out := Object{}
	for _, key := range fields {
		if wirejson.Has(value, key) {
			out[key] = value[key]
		}
	}
	return out
}

func PublicSpace(space Object) Object {
	out := PublicFields(space, "space_id", "name", "state", "summary", "session_name", "display_name", "auto_approve_spawn")
	out["project_id"] = space["space_id"]
	return out
}

func PublicTask(task Object) Object {
	out := PublicFields(task, "host_mode", "task_id", "space_id", "worker_id", "title", "instruction", "state", "queued", "cancel_requested",
		"result_received", "execution_stopped", "result_conflict", "execution_mode", "completion_basis", "self_reported_finished",
		"created_at", "started_at", "finished_at", "result_at")
	if wirejson.Str(out, "host_mode") == "" {
		out["host_mode"] = "unknown"
	}
	return out
}

func CleanCollabName(value string) string {
	value = strings.TrimSpace(value)
	if !CollabNameText.MatchString(value) || CollabOpaqueName.MatchString(value) ||
		strings.Trim(value, " ._·()（）-") == "" {
		return ""
	}
	return value
}

var nativeSessionTitle = regexp.MustCompile(`^[^\p{C}\p{Zl}\p{Zp}]{1,96}$`)

func CleanNativeSessionTitle(value string) string {
	value = textnorm.NFC(strings.TrimSpace(value))
	if !nativeSessionTitle.MatchString(value) || CollabOpaqueName.MatchString(value) ||
		strings.Contains(value, "[redacted]") {
		return ""
	}
	return value
}

func WorkerSessionName(worker, candidates Object) string {
	if wirejson.Str(worker, "attach_mode") == Cooperative {
		if title := CleanNativeSessionTitle(wirejson.Str(candidates, "session_name")); title != "" {
			return title
		}
	}
	for _, key := range []string{"session_name", "display_name", "role", "title"} {
		if name := CleanCollabName(wirejson.Str(candidates, key)); name != "" {
			return name
		}
	}
	cwd := wirejson.Str(candidates, "cwd")
	if cwd != "" && !strings.Contains(cwd, "[redacted]") {
		dir := CleanCollabName(path.Base(strings.ReplaceAll(cwd, `\`, "/")))
		tool := map[string]string{"codex": "Codex", "claude_code": "Claude Code", "trae": "TRAE"}[wirejson.Str(worker, "tool")]
		if tool != "" && dir != "" {
			return tool + " · " + dir
		}
	}
	key := wirejson.Str(worker, "worker_id")
	if !wirejson.Hash(key) {
		key = CollabDigest([]byte(key))
	}
	return "成员 #" + key[len(key)-6:]
}

func RedactBootstrapBearer(candidate string, registry map[string]Object, lengths []int, legacy bool) string {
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

func ValidMediaType(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	t, params, err := mime.ParseMediaType(s)
	return err == nil && strings.Count(t, "/") == 1 && len(params) == 0 && !strings.Contains(t, "*")
}

// Keep the public 403 response while distinguishing a renewable cooperative credential.
var StaleCooperativeCredential = model.ClassifiedFailure{Err: model.Forbidden, Reason: "credential_stale"}

func TaskTerminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}
