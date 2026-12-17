package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"connie/internal/cli/home"
	"connie/internal/local/agentadapter"
	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/local/localstore"
	"connie/internal/pkg/privatefs"
	"connie/internal/pkg/textnorm"
	"connie/skills"
)

var cooperativeSessionID = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,80}$`)
var localSessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)

type sessionBinding = localstore.Binding

func sendSessionID() string {
	if session := os.Getenv("CONNIE_SESSION_ID"); session != "" {
		return session
	}
	session, _ := agentadapter.FromEnvironment(os.Getenv)
	return session
}

func localSession(ctx context.Context, i home.Instance, name string, v values, pos []string,
	controlCall func(ctx context.Context, socket, token string, payload, out any) error,
	serverCall func(ctx context.Context, client *collabclient.HTTP, method, path, token string, body any) (map[string]any, error),
) (map[string]any, error) {
	var session string
	if name == "send" {
		if v["target"] != "" && v["target"] != "router" {
			return nil, flag.ErrHelp
		}
		session = sendSessionID()
		if !localSessionID.MatchString(session) {
			return nil, flag.ErrHelp
		}
	} else {
		session = first(v["session"], os.Getenv("CONNIE_SESSION_ID"))
	}
	attaching := name == "attach" || name == "collab start"
	mode := v["mode"]
	if mode != "" && mode != "controlled" && mode != "cooperative" {
		return nil, flag.ErrHelp
	}
	if session == "" && attaching && mode != "controlled" {
		session = "cs_" + identity.ID()
	}
	if !localSessionID.MatchString(session) || attaching && mode != "controlled" && !cooperativeSessionID.MatchString(session) {
		return nil, errors.New("session_required")
	}
	managedIdentity, err := identity.Read(i.Home)
	if err != nil {
		return nil, err
	}
	sock := i.Socket()
	call := func(payload any, out any) error {
		return controlCall(ctx, sock, managedIdentity.User, payload, out)
	}
	path, lock, err := localstore.LockBinding(i.Home, managedIdentity.Daemon, session, attaching)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	var b sessionBinding
	err = privatefs.ReadJSON(path, &b)
	if err != nil && (!attaching || !os.IsNotExist(err)) {
		return nil, err
	}
	save := func() error { return privatefs.WriteJSON(path, b) }
	if attaching && mode == "controlled" {
		if agentadapter.Tool(v["tool"]) != "codex" {
			return nil, flag.ErrHelp
		}
		request := first(v["request-id"], session+":attach:"+v["space"])
		op := "attach"
		if name == "collab start" {
			op = "start_controlled"
			request = first(v["request-id"], session+":create")
		}
		if b.Session != "" && b.Mode != "controlled" {
			return nil, errors.New("session binding mode mismatch")
		}
		var result map[string]any
		err := call(map[string]string{"op": op, "session_id": session, "space_id": v["space"], "request_id": request, "project_name": v["project-name"], "display_name": v["name"]}, &result)
		if err != nil {
			return nil, err
		}
		worker, _ := result["worker_id"].(string)
		space, _ := result["space_id"].(string)
		if worker == "" || space == "" {
			return nil, errors.New("controlled attachment not confirmed")
		}
		b = sessionBinding{Session: session, Origin: i.Origin(), Space: space, Worker: worker, Mode: "controlled", State: "attached", Request: request}
		out := bindingView(b)
		if name == "collab start" {
			out["state"] = "wake_accepted"
		}
		return out, save()
	}
	if attaching {
		tool := agentadapter.Tool(v["tool"])
		if tool == "" {
			return nil, flag.ErrHelp
		}
		if b.Session != "" && b.Mode != "cooperative" {
			return nil, errors.New("session binding mode mismatch")
		}
		if b.Session != "" && (b.Session != session || b.Origin != i.Origin()) {
			return nil, errors.New("session binding mismatch")
		}
		switching := name == "collab start" || v["space"] != "" && v["space"] != b.Space
		if switching && (b.State == "attached" || b.State == "detaching") {
			var current struct{ State string }
			if err := call(map[string]string{"op": "cooperative_status", "session_id": session, "space_id": b.Space,
				"registration": b.Registration, "membership_epoch": strconv.FormatInt(b.Epoch, 10)}, &current); err != nil {
				return nil, err
			}
			if current.State == "detached" {
				b.State = "detached"
			}
		}
		if b.Session == "" || b.State == "detached" {
			cwd := v["cwd"]
			if cwd == "" {
				cwd, err = os.Getwd()
				if err != nil {
					return nil, err
				}
			}
			if !filepath.IsAbs(cwd) {
				return nil, flag.ErrHelp
			}
			displayName := v["name"]
			if displayName == "" && tool == "codex" {
				codexHome := os.Getenv("CODEX_HOME")
				if codexHome == "" {
					if home, err := os.UserHomeDir(); err == nil {
						codexHome = filepath.Join(home, ".codex")
					}
				}
				title, _ := textnorm.NormalizeDisplayName(host.CodexThreadName(codexHome, os.Getenv("CODEX_THREAD_ID")))
				displayName = title
			}
			displayName = first(displayName, b.Name, session)
			registration := identity.ID() + identity.ID()
			b = sessionBinding{Session: session, Origin: i.Origin(), CWD: cwd, Mode: "cooperative", State: "pending_attach", Name: displayName,
				Request: first(v["request-id"], identity.ID()), Registration: registration, Space: v["space"], Tool: v["tool"]}
			if err = save(); err != nil {
				return nil, err
			}
		}
		if b.Session != session || b.Origin != i.Origin() || b.Mode != "cooperative" ||
			v["space"] != "" && v["space"] != b.Space || v["cwd"] != "" && v["cwd"] != b.CWD ||
			v["tool"] != "" && tool != agentadapter.Tool(b.Tool) {
			return nil, errors.New("session binding mismatch")
		}
		if b.State == "attached" {
			return bindingView(b), nil
		}
		var result struct {
			Space   string `json:"space_id"`
			Worker  string `json:"worker_id"`
			Session string `json:"session_id"`
			Mode    string `json:"attach_mode"`
			Epoch   int64  `json:"membership_epoch"`
		}
		op := "attach_cooperative"
		if name == "collab start" {
			op = "start_cooperative"
		}
		if err = call(map[string]string{"op": op, "session_id": session, "space_id": b.Space, "cwd": b.CWD,
			"request_id": b.Request, "registration": b.Registration, "display_name": b.Name, "project_name": v["project-name"], "tool": b.Tool}, &result); err != nil {
			return nil, err
		}
		if result.Session != session || result.Mode != "cooperative" || result.Space == "" || result.Worker == "" || result.Epoch < 1 {
			return nil, errors.New("unconfirmed session binding")
		}
		b.State, b.Space, b.Worker, b.Epoch = "attached", result.Space, result.Worker, result.Epoch
		return bindingView(b), save()
	}
	if name == "send" && v["space"] != "" && v["space"] != b.Space {
		return nil, flag.ErrHelp
	}
	if b.Session != session || b.Origin != i.Origin() || b.Space == "" || b.Worker == "" ||
		name == "inbox" && v["space"] != "" && v["space"] != b.Space {
		return nil, errors.New("session binding mismatch")
	}
	if b.Mode == "controlled" {
		payload := map[string]string{"space_id": b.Space, "worker_id": b.Worker, "session_id": session}
		switch name {
		case "inbox":
			payload["op"] = "controlled_member_credential"
			var credential struct{ Token string }
			if err := call(payload, &credential); err != nil {
				return nil, err
			}
			if credential.Token == "" {
				return nil, errors.New("missing session credential")
			}
			client, err := collabclient.New(b.Origin)
			if err != nil {
				return nil, err
			}
			return readInbox(collabclient.Route("spaces", b.Space, "workers", b.Worker, "inbox"), v, func(method, path string, body any) (map[string]any, error) {
				return serverCall(ctx, client, method, path, credential.Token, body)
			})
		case "detach":
			payload["op"], payload["request_id"] = "detach_controlled", b.Request+":detach"
		case "context":
			payload["op"] = "controlled_context"
		case "send":
			payload["op"], payload["text"], payload["request_id"] = "controlled_send", v["text"], first(v["request-id"], identity.ID())
			if v["reply-to"] != "" {
				payload["item_id"] = v["reply-to"]
			}
		default:
			return nil, errors.New("controlled reports and inputs require native host evidence")
		}
		var result map[string]any
		if err = call(payload, &result); err != nil {
			return nil, err
		}
		if name == "detach" {
			b.State, _ = result["state"].(string)
			if b.State != "detached" && b.State != "detaching" {
				return nil, errors.New("detach was not confirmed")
			}
			if err = save(); err != nil {
				return nil, err
			}
		}
		return result, nil
	}
	if b.Mode != "cooperative" {
		return nil, errors.New("invalid session mode")
	}

	request := func(op string) map[string]any {
		return map[string]any{"op": op, "session_id": session, "space_id": b.Space, "registration": b.Registration,
			"membership_epoch": strconv.FormatInt(b.Epoch, 10)}
	}
	creds := func(task, refresh bool) (string, error) {
		in := request("member_credential")
		if task {
			in["op"], in["task_id"], in["request_id"] = "task_credential", b.Task, b.Claim
		}
		in["refresh"] = refresh
		var out struct {
			Token string
			Epoch string `json:"server_epoch"`
		}
		if err := call(in, &out); err != nil {
			return "", err
		}
		if out.Token == "" || out.Epoch == "" {
			return "", errors.New("missing session credential")
		}
		return out.Token, nil
	}
	client, err := collabclient.New(b.Origin)
	if err != nil {
		return nil, err
	}
	withCredential := func(task bool, send func(token string) (map[string]any, error)) (map[string]any, error) {
		return cooperativeRequest(func(refresh bool) (string, error) { return creds(task, refresh) }, send)
	}
	send := func(task bool, method, path string, payload any) (map[string]any, error) {
		return withCredential(task, func(token string) (map[string]any, error) {
			return serverCall(ctx, client, method, path, token, payload)
		})
	}
	base := collabclient.Route("spaces", b.Space)
	worker := collabclient.Route("spaces", b.Space, "workers", b.Worker)
	switch name {
	case "artifact add":
		if b.Task == "" || b.Claim == "" {
			return nil, errors.New("no task claimed")
		}
		path, id := collabclient.Route("spaces", b.Space, "tasks", b.Task, "artifacts"), first(v["request-id"], identity.ID())
		return publishArtifactWithCredential(ctx, client, path, id, i.Home, pos[0], func(send func(token string) (map[string]any, error)) (map[string]any, error) {
			return withCredential(true, send)
		})
	case "claim":
		if b.State != "attached" || b.Task != "" || !localSessionID.MatchString(pos[0]) {
			return nil, errors.New("session unavailable for claim")
		}
		pending := b.PendingClaim != ""
		if !pending {
			b.PendingClaim, b.ClaimRequest = pos[0], first(v["request-id"], identity.ID())
			if err = save(); err != nil {
				return nil, err
			}
		}
		if b.PendingClaim != pos[0] {
			return nil, errors.New("another claim is pending")
		}
		op := request("claim_cooperative")
		op["task_id"], op["request_id"] = b.PendingClaim, b.ClaimRequest
		var result map[string]any
		if err = call(op, &result); err != nil {
			var dial *ipc.DialError
			unsent := !pending && errors.As(err, &dial)
			var fault *ipc.ResponseError
			// Preflight failures describe this attempt. Preserve an older
			// uncertain claim unless the Server confirms the task is absent.
			if errors.As(err, &fault) {
				unsent = fault.ClaimOutcome == "not_sent" && (!pending || fault.Status == http.StatusNotFound)
			}
			if unsent || fault != nil && fault.ClaimOutcome == "rejected" {
				b.PendingClaim, b.ClaimRequest = "", ""
				err = errors.Join(err, save())
			}
			return nil, err
		}
		task, _ := result["task_id"].(string)
		claim, _ := result["claim_id"].(string)
		if task != b.PendingClaim || !localSessionID.MatchString(claim) {
			return nil, errors.New("claim binding mismatch")
		}
		b.Task, b.Claim, b.Seq = task, claim, 0
		b.PendingClaim, b.ClaimRequest = "", ""
		if err = save(); err != nil {
			return nil, err
		}
		return result, nil
	case "report":
		if b.Task == "" || b.Claim == "" || v["task"] != "" && v["task"] != b.Task {
			return nil, errors.New("no matching task claimed")
		}
		kind := pos[0]
		if (kind != "result" && kind != "progress" && kind != "blocked") || v["evidence"] != "" ||
			kind != "result" && (v["outcome"] != "" || v["state"] != "") {
			return nil, flag.ErrHelp
		}
		var payload map[string]any
		if len(b.Pending) > 0 {
			decoder := json.NewDecoder(bytes.NewReader(b.Pending))
			decoder.UseNumber()
			if err = decoder.Decode(&payload); err != nil {
				return nil, err
			}
			if payload["kind"] != kind {
				return nil, errors.New("another report is pending")
			}
		} else {
			seq := b.Seq + 1
			if v["seq"] != "" {
				want, e := strconv.ParseInt(v["seq"], 10, 64)
				if e != nil || want != seq {
					return nil, flag.ErrHelp
				}
			}
			payload = map[string]any{"request_id": first(v["request-id"], identity.ID()), "seq": seq, "kind": kind}
			if v["summary"] != "" {
				payload["summary"] = v["summary"]
			}
			if kind == "result" {
				state := first(v["outcome"], first(v["state"], "succeeded"))
				if state != "succeeded" && state != "failed" && state != "cancelled" {
					return nil, flag.ErrHelp
				}
				payload["evidence"] = map[string]any{"source": "self_report", "work_finished": true,
					"state": state, "task_id": b.Task, "claim_id": b.Claim, "session_id": b.Session, "membership_epoch": b.Epoch}
			}
			b.Pending, err = json.Marshal(payload)
			if err != nil {
				return nil, err
			}
			if err = save(); err != nil {
				return nil, err
			}
		}
		result, err := send(true, http.MethodPost, collabclient.Route("spaces", b.Space, "tasks", b.Task, "reports"), payload)
		if err != nil {
			return nil, err
		}
		ack, _ := result["last_seq"].(json.Number)
		sequence, err := ack.Int64()
		if err != nil || sequence < b.Seq+1 {
			return nil, errors.New("report ACK not confirmed")
		}
		b.Pending = nil
		b.Seq = sequence
		if kind == "result" {
			b.Task, b.Claim = "", ""
			if b.State == "detaching" {
				b.State = "detached"
			}
		}
		return result, save()
	}
	switch name {
	case "inbox":
		out, err := readInbox(worker+"/inbox", v, func(method, path string, body any) (map[string]any, error) {
			return send(false, method, path, body)
		})
		if err != nil || out == nil || !b.GuidancePending || v["ack"] != "" {
			return out, err
		}
		out["collaboration_instructions"] = skills.CooperativeGuidance(b.Space, b.Worker)
		b.GuidancePending = false
		return out, save()
	case "context":
		return send(false, http.MethodGet, base, nil)
	case "send":
		payload := messagePayload(v)
		payload["request_id"] = first(v["request-id"], identity.ID())
		return send(false, http.MethodPost, base+"/router/messages", payload)
	case "detach":
		if b.State == "detached" {
			return bindingView(b), nil
		}
		if b.PendingClaim != "" {
			return nil, errors.New("claim response is pending")
		}
		out, err := send(false, http.MethodPost, worker+"/detach", map[string]any{"request_id": b.Request + ":detach"})
		if err != nil {
			return nil, err
		}
		state, _ := out["state"].(string)
		if state != "detached" && state != "detaching" {
			return nil, errors.New("detach was not confirmed")
		}
		b.State = state
		return out, save()
	default:
		return nil, flag.ErrHelp
	}
}

func readInbox(path string, v values, send func(method, path string, payload any) (map[string]any, error)) (map[string]any, error) {
	if id := v["ack"]; id != "" {
		if !localSessionID.MatchString(id) {
			return nil, flag.ErrHelp
		}
		return send(http.MethodPost, path+"/"+id+"/ack", map[string]any{"request_id": "inbox:" + id})
	}
	if item := v["item"]; item != "" {
		if !localSessionID.MatchString(item) || v["after"] != "" {
			return nil, flag.ErrHelp
		}
		return send(http.MethodGet, path+"/"+item, nil)
	}
	after, err := strconv.ParseInt(first(v["after"], "0"), 10, 64)
	if err != nil || after < 0 {
		return nil, flag.ErrHelp
	}
	return send(http.MethodGet, path+"?after="+strconv.FormatInt(after, 10), nil)
}

func cooperativeRequest(credential func(refresh bool) (string, error), send func(token string) (map[string]any, error)) (map[string]any, error) {
	token, err := credential(false)
	if err != nil {
		return nil, err
	}
	out, err := send(token)
	if !collabclient.IsAuthRejection(err) {
		return out, err
	}
	token, err = credential(true)
	if err != nil {
		return nil, err
	}
	return send(token)
}

func bindingView(b sessionBinding) map[string]any {
	view := map[string]any{"session_id": b.Session, "space_id": b.Space, "worker_id": b.Worker, "state": b.State, "attach_mode": b.Mode, "membership_epoch": b.Epoch}
	if b.Mode == "cooperative" && b.State == "attached" {
		view["collaboration_instructions"] = skills.CooperativeGuidance(b.Space, b.Worker)
	}
	return view
}
