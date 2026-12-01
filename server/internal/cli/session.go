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

	"connie/server"
	"connie/server/internal/control"
	"connie/server/internal/daemon"
	"connie/server/internal/host"
	"connie/server/internal/lifecycle"
	"connie/server/internal/privatefs"
)

var cooperativeSessionID = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,80}$`)
var localSessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)

type sessionBinding struct {
	Epoch        int64           `json:"membership_epoch,omitempty"`
	Session      string          `json:"session_id"`
	Space        string          `json:"space_id,omitempty"`
	Worker       string          `json:"worker_id,omitempty"`
	Origin       string          `json:"server"`
	Registration string          `json:"registration"`
	CWD          string          `json:"cwd"`
	Name         string          `json:"display_name,omitempty"`
	Mode         string          `json:"attach_mode"`
	State        string          `json:"state"`
	Request      string          `json:"request_id"`
	Task         string          `json:"task_id,omitempty"`
	Claim        string          `json:"claim_id,omitempty"`
	Seq          int64           `json:"seq"`
	Pending      json.RawMessage `json:"pending_report,omitempty"`
	PendingClaim string          `json:"pending_claim,omitempty"`
	ClaimRequest string          `json:"claim_request,omitempty"`
}

func localSession(ctx context.Context, i lifecycle.Instance, name string, v values, pos []string,
	controlCall func(context.Context, string, string, any, any) error,
	serverCall func(context.Context, *daemon.HTTP, string, string, string, any) (map[string]any, error),
) (map[string]any, error) {
	session := first(v["session"], os.Getenv("CONNIE_SESSION_ID"))
	attaching := name == "attach" || name == "collab start"
	mode := v["mode"]
	if mode != "" && mode != "controlled" && mode != "cooperative" {
		return nil, flag.ErrHelp
	}
	if session == "" && attaching && mode != "controlled" {
		session = "cs_" + host.ID()
	}
	if !localSessionID.MatchString(session) || attaching && mode != "controlled" && !cooperativeSessionID.MatchString(session) {
		return nil, errors.New("session_required")
	}
	identity, err := daemon.ReadIdentity(i.Home)
	if err != nil {
		return nil, err
	}
	sock := i.Socket()
	call := func(payload any, out any) error {
		return controlCall(ctx, sock, identity.User, payload, out)
	}
	dir := filepath.Join(i.Home, "sessions")
	for _, path := range []string{dir, filepath.Join(dir, identity.Daemon), filepath.Join(dir, identity.Daemon, session)} {
		if attaching {
			if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
				return nil, err
			}
		}
		if err := privatefs.CheckDirectory(path); err != nil {
			return nil, err
		}
		dir = path
	}
	lock, err := privatefs.Lock(filepath.Join(dir, "lock"), false)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	path := filepath.Join(dir, "binding.json")
	var b sessionBinding
	err = privatefs.ReadJSON(path, &b)
	if err != nil && (!attaching || !os.IsNotExist(err)) {
		return nil, err
	}
	save := func() error { return privatefs.WriteJSON(path, b) }
	if attaching && mode == "controlled" {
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
		err := call(map[string]string{"op": op, "session_id": session, "space_id": v["space"], "request_id": request, "goal": v["goal"], "display_name": v["name"]}, &result)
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
			if displayName == "" {
				codexHome := os.Getenv("CODEX_HOME")
				if codexHome == "" {
					if home, err := os.UserHomeDir(); err == nil {
						codexHome = filepath.Join(home, ".codex")
					}
				}
				title, _ := server.NormalizeDisplayName(host.CodexThreadName(codexHome, os.Getenv("CODEX_THREAD_ID")))
				displayName = first(title, b.Name, session)
			}
			registration := host.ID() + host.ID()
			b = sessionBinding{Session: session, Origin: i.Origin(), CWD: cwd, Mode: "cooperative", State: "pending_attach", Name: displayName,
				Request: first(v["request-id"], host.ID()), Registration: registration, Space: v["space"]}
			if err = save(); err != nil {
				return nil, err
			}
		}
		if b.Session != session || b.Origin != i.Origin() || b.Mode != "cooperative" ||
			v["space"] != "" && v["space"] != b.Space || v["cwd"] != "" && v["cwd"] != b.CWD {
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
			"request_id": b.Request, "registration": b.Registration, "display_name": b.Name, "goal": v["goal"]}, &result); err != nil {
			return nil, err
		}
		if result.Session != session || result.Mode != "cooperative" || result.Space == "" || result.Worker == "" || result.Epoch < 1 {
			return nil, errors.New("unconfirmed session binding")
		}
		b.State, b.Space, b.Worker, b.Epoch = "attached", result.Space, result.Worker, result.Epoch
		return bindingView(b), save()
	}
	if b.Session != session || b.Origin != i.Origin() || b.Space == "" || b.Worker == "" {
		return nil, errors.New("session binding mismatch")
	}
	if b.Mode == "controlled" {
		payload := map[string]string{"space_id": b.Space, "worker_id": b.Worker, "session_id": session}
		switch name {
		case "detach":
			payload["op"], payload["request_id"] = "detach_controlled", b.Request+":detach"
		case "context":
			payload["op"] = "controlled_context"
		case "ask-router":
			payload["op"], payload["goal"], payload["request_id"] = "controlled_question", pos[0], host.ID()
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
	client, err := daemon.NewHTTP(b.Origin)
	if err != nil {
		return nil, err
	}
	withCredential := func(task bool, send func(string) (map[string]any, error)) (map[string]any, error) {
		return cooperativeRequest(func(refresh bool) (string, error) { return creds(task, refresh) }, send)
	}
	send := func(task bool, method, path string, payload any) (map[string]any, error) {
		return withCredential(task, func(token string) (map[string]any, error) {
			return serverCall(ctx, client, method, path, token, payload)
		})
	}
	base := daemon.Route("spaces", b.Space)
	worker := daemon.Route("spaces", b.Space, "workers", b.Worker)
	switch name {
	case "artifact add":
		if b.Task == "" || b.Claim == "" {
			return nil, errors.New("no task claimed")
		}
		path, id := daemon.Route("spaces", b.Space, "tasks", b.Task, "artifacts"), first(v["request-id"], host.ID())
		return publishArtifactWithCredential(ctx, client, path, id, i.Home, pos[0], func(send func(string) (map[string]any, error)) (map[string]any, error) {
			return withCredential(true, send)
		})
	case "claim":
		if b.State != "attached" || b.Task != "" || !localSessionID.MatchString(pos[0]) {
			return nil, errors.New("session unavailable for claim")
		}
		pending := b.PendingClaim != ""
		if !pending {
			b.PendingClaim, b.ClaimRequest = pos[0], first(v["request-id"], host.ID())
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
			var dial *control.DialError
			unsent := !pending && errors.As(err, &dial)
			var fault *control.ResponseError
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
			payload = map[string]any{"request_id": first(v["request-id"], host.ID()), "seq": seq, "kind": kind}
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
		result, err := send(true, http.MethodPost, daemon.Route("spaces", b.Space, "tasks", b.Task, "reports"), payload)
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
		if id := v["ack"]; id != "" {
			if !localSessionID.MatchString(id) {
				return nil, flag.ErrHelp
			}
			return send(false, http.MethodPost, worker+"/inbox/"+id+"/ack",
				map[string]any{"request_id": "inbox:" + id})
		}
		after := int64(0)
		if v["after"] != "" {
			after, err = strconv.ParseInt(v["after"], 10, 64)
			if err != nil || after < 0 {
				return nil, flag.ErrHelp
			}
		}
		return send(false, http.MethodGet, worker+"/inbox?after="+strconv.FormatInt(after, 10), nil)
	case "context":
		return send(false, http.MethodGet, base, nil)
	case "ask-router":
		return send(false, http.MethodPost, base+"/questions", map[string]any{"request_id": host.ID(), "text": pos[0]})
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

func cooperativeRequest(credential func(refresh bool) (string, error), send func(string) (map[string]any, error)) (map[string]any, error) {
	token, err := credential(false)
	if err != nil {
		return nil, err
	}
	out, err := send(token)
	if !daemon.IsAuthRejection(err) {
		return out, err
	}
	token, err = credential(true)
	if err != nil {
		return nil, err
	}
	return send(token)
}

func bindingView(b sessionBinding) map[string]any {
	return map[string]any{"session_id": b.Session, "space_id": b.Space, "worker_id": b.Worker, "state": b.State, "attach_mode": b.Mode, "membership_epoch": b.Epoch}
}
