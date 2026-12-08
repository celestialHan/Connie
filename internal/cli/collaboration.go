package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	homectl "connie/internal/cli/home"
	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/local/localstore"
	"connie/internal/pkg/privatefs"
)

type collaborationCommand struct {
	role, fields string
	positional   int
}

var collaborationCommands = map[string]collaborationCommand{
	"login": {"user", "", 0}, "session open": {"user", "cwd tool", 0},
	"approvals list": {"user", "", 0}, "approvals approve": {"user", "binding-hash request-id", 1},
	"approvals reject": {"user", "binding-hash request-id", 1},
	"collab start":     {"worker", "project-name session request-id mode cwd name tool", 0}, "attach": {"worker", "space mode session name cwd request-id tool", 0},
	"inbox": {"worker", "space session ack after item", 0}, "claim": {"worker", "session request-id", 1},
	"detach": {"worker", "session", 0}, "context": {"worker", "session", 0},
	"report": {"worker", "session task seq summary evidence request-id state outcome", 1}, "artifact add": {"worker", "session request-id", 1},
	"space view": {"router", "space", 0}, "workers list": {"router", "space", 0}, "collab log": {"router", "space after limit", 0},
	"artifacts list": {"router", "space", 0}, "dispatch": {"router", "space worker instruction request-id", 0},
	"steer": {"router", "space task instruction request-id", 0}, "cancel": {"router", "space task reason request-id", 0},
	"decision request": {"router", "space question request-id", 0}, "reply": {"router", "space message text request-id", 0},
	"send":          {"", "space target text reply-to request-id", -1},
	"collab finish": {"router", "space summary request-id", 0}, "worker spawn": {"router", "space role cwd tool reason request-id", 0},
}

var bindingHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var secretText = regexp.MustCompile(`(?i)Bearer [A-Za-z0-9._~+/=-]+`)

type userSession struct {
	Server string `json:"server"`
	Token  string `json:"token"`
}

type roleSession struct {
	Space     string          `json:"space_id"`
	Worker    string          `json:"worker_id"`
	Task      string          `json:"task_id"`
	Session   string          `json:"session_id"`
	Scope     json.RawMessage `json:"scope"`
	Evidence  json.RawMessage `json:"evidence"`
	Sequence  int64           `json:"seq"`
	Artifacts []string        `json:"artifact_ids"`
}

func messagePayload(v values) map[string]any {
	payload := map[string]any{"text": v["text"]}
	if v["reply-to"] != "" {
		payload["item_id"] = v["reply-to"]
	}
	return payload
}

func collaboration(ctx context.Context, home, name string, args []string, newClient func(origin string) (*collabclient.HTTP, error)) (map[string]any, error) {
	spec, ok := collaborationCommands[name]
	if !ok {
		return nil, flag.ErrHelp
	}
	v, pos, err := options(args, "", spec.fields, spec.positional)
	if err != nil {
		return nil, err
	}
	if name == "send" {
		if len(pos) != 0 {
			if v["text"] != "" {
				return nil, flag.ErrHelp
			}
			v["text"] = pos[0]
		}
		target := v["target"]
		if v["text"] == "" || v["reply-to"] != "" && !localSessionID.MatchString(v["reply-to"]) ||
			target != "" && (!localSessionID.MatchString(target) || strings.HasPrefix(target, "cs_")) {
			return nil, flag.ErrHelp
		}
	}
	routerSocket, routerKey := os.Getenv(ipc.RouterSocketEnv), os.Getenv(ipc.RouterKeyEnv)
	if name == "inbox" && v["session"] == "" && (routerSocket != "" || routerKey != "" || os.Getenv("CONNIE_ROUTER_TOKEN") != "") {
		spec.role = "router"
	}
	instance, loadErr := homectl.Load(home)
	origin := os.Getenv("CONNIE_SERVER")
	if origin == "" && loadErr == nil && instance.Port != 0 {
		origin = instance.Origin()
	}
	routerSession := routerKey != "" && filepath.IsAbs(routerSocket)
	if name == "send" {
		bound := loadErr == nil && instance.Daemon != nil && origin == instance.Origin() && hasSendBinding(instance)
		worker := bound || os.Getenv("CONNIE_WORKER_TOKEN") != ""
		router := os.Getenv("CONNIE_ROUTER_TOKEN") != "" || routerSession
		switch v["target"] {
		case "":
			if !worker || router {
				return nil, flag.ErrHelp
			}
			spec.role = "worker"
		case "router":
			if !worker {
				return nil, flag.ErrHelp
			}
			spec.role = "worker"
		default:
			if !router {
				return nil, flag.ErrHelp
			}
			spec.role = "router"
		}
		if spec.role == "worker" && bound {
			return localSession(ctx, instance, name, v, nil, ipc.Call, collabRequest)
		}
	}
	managedRouter := spec.role == "router" && (routerSession || name != "send" && (routerSocket != "" || routerKey != ""))
	token := os.Getenv("CONNIE_" + strings.ToUpper(spec.role) + "_TOKEN")
	if name != "send" && spec.role == "worker" && token == "" && v["mode"] != "controlled" &&
		first(v["session"], os.Getenv("CONNIE_SESSION_ID")) == "" {
		session, tool := agentadapter.FromEnvironment(os.Getenv)
		if session != "" {
			v["session"] = session
			if v["tool"] == "" {
				v["tool"] = tool
			}
		}
	}
	if name == "attach" || name == "collab start" || name == "claim" ||
		name == "inbox" && spec.role == "worker" ||
		spec.role == "worker" && token == "" && first(v["session"], os.Getenv("CONNIE_SESSION_ID")) != "" {
		if loadErr != nil || instance.Daemon == nil || origin != instance.Origin() {
			return nil, errors.New("local daemon required")
		}
		return localSession(ctx, instance, name, v, pos, ipc.Call, collabRequest)
	}
	if spec.role == "user" {
		var saved userSession
		e := privatefs.ReadJSON(filepath.Join(home, "user.json"), &saved)
		if e == nil && name != "login" {
			if origin != "" && origin != saved.Server {
				return nil, errors.New("user session origin mismatch")
			}
			origin, token = saved.Server, saved.Token
		} else if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		if token == "" && instance.Port != 0 && origin == instance.Origin() {
			if err := instance.VerifyServer(ctx); err != nil {
				return nil, err
			}
			id, err := identity.Read(home)
			if err != nil {
				return nil, err
			}
			token = id.User
		}
	}
	var client *collabclient.HTTP
	var send func(method, path string, body any) (map[string]any, error)
	if managedRouter {
		if routerKey == "" || !filepath.IsAbs(routerSocket) {
			return nil, errors.New("Router session connection required")
		}
		send = func(method, path string, body any) (map[string]any, error) {
			request := ipc.RouterRequest{Method: method, Path: path}
			if body != nil {
				raw, err := json.Marshal(body)
				if err != nil {
					return nil, err
				}
				request.Body = raw
			}
			var raw json.RawMessage
			if err := ipc.CallRouter(ctx, routerSocket, routerKey, request, &raw); err != nil {
				return nil, err
			}
			return collabResult(raw, routerKey)
		}
	} else {
		if origin == "" || token == "" {
			if name == "send" {
				return nil, flag.ErrHelp
			}
			return nil, errors.New("session credential required")
		}
		client, err = newClient(origin)
		if err != nil {
			return nil, err
		}
		send = func(method, path string, body any) (map[string]any, error) {
			return collabRequest(ctx, client, method, path, token, body)
		}
	}
	get := func(path string) (map[string]any, error) {
		return send(http.MethodGet, path, nil)
	}
	post := func(path string, payload map[string]any) (map[string]any, error) {
		request := v["request-id"]
		if request == "" {
			request = identity.ID()
		}
		payload["request_id"] = request
		return send(http.MethodPost, path, payload)
	}
	if spec.role == "user" {
		switch name {
		case "login":
			if _, err := get(collabclient.Route("approvals")); err != nil {
				return nil, err
			}
			if err := os.Mkdir(home, 0700); err != nil && !os.IsExist(err) {
				return nil, err
			}
			if err := privatefs.WriteJSON(filepath.Join(home, "user.json"), userSession{origin, token}); err != nil {
				return nil, err
			}
			return map[string]any{"state": "authenticated"}, nil
		case "session open":
			if v["tool"] != "codex" || !filepath.IsAbs(v["cwd"]) {
				return nil, flag.ErrHelp
			}
			if instance.Daemon == nil || origin != instance.Origin() {
				return nil, errors.New("local daemon required")
			}
			var result map[string]any
			err := ipc.Call(ctx, instance.Socket(), token, map[string]string{"op": "open_session", "cwd": v["cwd"], "tool": "codex"}, &result)
			return result, err
		case "approvals list":
			return get(collabclient.Route("approvals"))
		default:
			if !bindingHash.MatchString(v["binding-hash"]) {
				return nil, flag.ErrHelp
			}
			return post(collabclient.Route("approvals", pos[0]), map[string]any{"binding_hash": v["binding-hash"], "decision": strings.TrimPrefix(name, "approvals ")})
		}
	}
	var session roleSession
	if raw := os.Getenv("CONNIE_SESSION"); raw != "" {
		if len(raw) > 64*1024 || json.Unmarshal([]byte(raw), &session) != nil {
			return nil, flag.ErrHelp
		}
	}
	if v["session"] != "" && v["session"] != session.Session {
		return nil, errors.New("role session mismatch")
	}
	space := first(v["space"], session.Space, os.Getenv("CONNIE_SPACE_ID"))
	if space == "" {
		if name == "send" {
			return nil, flag.ErrHelp
		}
		return nil, errors.New("space required")
	}
	base := collabclient.Route("spaces", space)
	task := first(v["task"], session.Task, os.Getenv("CONNIE_TASK_ID"))
	taskPath := collabclient.Route("spaces", space, "tasks", task)
	switch name {
	case "space view", "context":
		return get(base)
	case "inbox":
		return readInbox(base+"/inbox", v, send)
	case "workers list":
		return get(base + "/workers")
	case "collab log":
		query := url.Values{}
		if raw, present := v["after"]; present {
			after, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || after < 0 {
				return nil, flag.ErrHelp
			}
			query.Set("after", strconv.FormatInt(after, 10))
			query.Set("limit", "12")
		}
		if raw, present := v["limit"]; present {
			limit, err := strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > 100 {
				return nil, flag.ErrHelp
			}
			query.Set("limit", strconv.Itoa(limit))
		}
		path := base + "/log"
		if len(query) > 0 {
			path += "?" + query.Encode()
		}
		return get(path)
	case "artifacts list":
		return get(base + "/artifacts")
	case "collab finish":
		if v["summary"] == "" {
			return nil, flag.ErrHelp
		}
		return post(base+"/finish", map[string]any{"summary": v["summary"]})
	case "worker spawn":
		if v["tool"] != "codex" || v["role"] == "" || !filepath.IsAbs(v["cwd"]) || v["reason"] == "" {
			return nil, flag.ErrHelp
		}
		return post(base+"/spawns", map[string]any{"role": v["role"], "cwd": v["cwd"], "tool": "codex", "reason": v["reason"]})
	case "dispatch":
		if v["worker"] == "" || v["instruction"] == "" || len(session.Scope) == 0 {
			return nil, flag.ErrHelp
		}
		return post(base+"/tasks", map[string]any{"worker_id": v["worker"], "instruction": v["instruction"], "scope": session.Scope})
	case "steer":
		if task == "" || v["instruction"] == "" {
			return nil, flag.ErrHelp
		}
		return post(taskPath+"/steer", map[string]any{"instruction": v["instruction"]})
	case "cancel":
		if task == "" || v["reason"] == "" {
			return nil, flag.ErrHelp
		}
		return post(taskPath+"/cancel", map[string]any{"reason": v["reason"]})
	case "decision request":
		if v["question"] == "" {
			return nil, flag.ErrHelp
		}
		return post(base+"/decisions", map[string]any{"question": v["question"]})
	case "reply":
		if v["message"] == "" || v["text"] == "" {
			return nil, flag.ErrHelp
		}
		return post(collabclient.Route("spaces", space, "messages", v["message"], "replies"), map[string]any{"text": v["text"]})
	case "send":
		path := base + "/router/messages"
		if spec.role == "router" {
			path = collabclient.Route("spaces", space, "workers", v["target"], "messages")
		}
		return post(path, messagePayload(v))
	case "detach":
		worker := first(session.Worker, os.Getenv("CONNIE_WORKER_ID"))
		if worker == "" {
			return nil, flag.ErrHelp
		}
		return post(collabclient.Route("spaces", space, "workers", worker, "detach"), map[string]any{})
	case "report":
		seq := session.Sequence
		if v["seq"] != "" {
			seq, err = strconv.ParseInt(v["seq"], 10, 64)
		}
		if task == "" || err != nil || seq < 1 || (pos[0] != "progress" && pos[0] != "blocked" && pos[0] != "result") {
			return nil, flag.ErrHelp
		}
		evidence := session.Evidence
		if v["evidence"] != "" {
			evidence = json.RawMessage(v["evidence"])
		}
		payload := map[string]any{"seq": seq, "kind": pos[0]}
		if len(evidence) > 0 {
			if !json.Valid(evidence) {
				return nil, flag.ErrHelp
			}
			payload["evidence"] = evidence
		}
		if v["summary"] != "" {
			payload["summary"] = v["summary"]
		}
		if session.Artifacts != nil {
			payload["artifact_ids"] = session.Artifacts
		}
		return post(taskPath+"/reports", payload)
	case "artifact add":
		if task == "" {
			return nil, flag.ErrHelp
		}
		return publishArtifact(ctx, client, taskPath+"/artifacts", token, first(v["request-id"], identity.ID()), home, pos[0])
	default:
		return nil, &collabclient.HTTPError{Status: 409, Code: "not_ready"}
	}
}

func hasSendBinding(instance homectl.Instance) bool {
	session := sendSessionID()
	if !localSessionID.MatchString(session) {
		return false
	}
	id, err := identity.Read(instance.Home)
	if err != nil {
		return false
	}
	b, err := localstore.ReadBinding(instance.Home, id.Daemon, session)
	return err == nil && b.Session == session && b.Origin == instance.Origin() && b.Space != "" && b.Worker != "" &&
		(b.Mode == "controlled" || b.Mode == "cooperative") && b.State != "detached"
}

func first(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func collabRequest(ctx context.Context, client *collabclient.HTTP, method, path, token string, body any) (map[string]any, error) {
	raw, err := client.Request(ctx, method, path, token, body, 4*1024*1024)
	if err != nil {
		return nil, err
	}
	return collabResult(raw, token)
}

func collabResult(raw json.RawMessage, credential string) (map[string]any, error) {
	var out map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	scrub(out, credential)
	return out, nil
}

func scrub(value any, token string) any {
	switch v := value.(type) {
	case string:
		return secretText.ReplaceAllString(strings.ReplaceAll(v, token, "[redacted]"), "[redacted]")
	case []any:
		for i, item := range v {
			v[i] = scrub(item, token)
		}
	case map[string]any:
		for key, item := range v {
			switch key {
			case "token", "approval_ticket", "attach_proof", "lease":
				delete(v, key)
			default:
				v[key] = scrub(item, token)
			}
		}
	}
	return value
}
