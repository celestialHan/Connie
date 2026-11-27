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

	"connie/server/internal/control"
	"connie/server/internal/daemon"
	"connie/server/internal/host"
	"connie/server/internal/lifecycle"
	"connie/server/internal/privatefs"
)

var localSessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)

type sessionBinding struct {
	Cursor       int64           `json:"inbox_cursor,omitempty"`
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

func localSession(ctx context.Context, i lifecycle.Instance, name string, v values, pos []string) (map[string]any, error) {
	session := first(v["session"], os.Getenv("CONNIE_SESSION_ID"))
	attaching := name == "attach" || name == "collab start"
	mode := v["mode"]
	if mode != "" && mode != "controlled" && mode != "cooperative" {
		return nil, flag.ErrHelp
	}
	if session == "" && attaching && mode != "controlled" {
		session = host.ID()
	}
	if !localSessionID.MatchString(session) {
		return nil, errors.New("session_required")
	}
	identity, err := daemon.ReadIdentity(i.Home)
	if err != nil {
		return nil, err
	}
	sock := i.Socket()
	call := func(payload map[string]string, out any) error {
		return control.Call(ctx, sock, identity.User, payload, out)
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
		err := call(map[string]string{"op": op, "session_id": session, "space_id": v["space"], "request_id": request, "goal": v["goal"]}, &result)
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
			registration := b.Registration
			if registration == "" {
				registration = host.ID() + host.ID()
			}
			b = sessionBinding{Session: session, Origin: i.Origin(), CWD: cwd, Mode: "cooperative", State: "pending_attach", Name: v["name"],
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
		}
		op := "attach_cooperative"
		if name == "collab start" {
			op = "start_cooperative"
		}
		if err = call(map[string]string{"op": op, "session_id": session, "space_id": b.Space, "cwd": b.CWD,
			"request_id": b.Request, "registration": b.Registration, "display_name": b.Name, "goal": v["goal"]}, &result); err != nil {
			return nil, err
		}
		if result.Session != session || result.Mode != "cooperative" || result.Space == "" || result.Worker == "" {
			return nil, errors.New("unconfirmed session binding")
		}
		b.State, b.Space, b.Worker = "attached", result.Space, result.Worker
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

	request := func(op string) map[string]string {
		return map[string]string{"op": op, "session_id": session, "space_id": b.Space, "registration": b.Registration}
	}
	creds := func(task bool) (string, error) {
		in := request("member_credential")
		if task {
			in["op"], in["task_id"], in["request_id"] = "task_credential", b.Task, b.Claim
		}
		var out struct{ Token string }
		if err := call(in, &out); err != nil {
			return "", err
		}
		if out.Token == "" {
			return "", errors.New("missing session credential")
		}
		return out.Token, nil
	}
	client, err := daemon.NewHTTP(b.Origin)
	if err != nil {
		return nil, err
	}
	base := daemon.Route("spaces", b.Space)
	worker := daemon.Route("spaces", b.Space, "workers", b.Worker)
	switch name {
	case "artifact add":
		if b.Task == "" || b.Claim == "" {
			return nil, errors.New("no task claimed")
		}
		token, err := creds(true)
		if err != nil {
			return nil, err
		}
		return publishArtifact(ctx, client, daemon.Route("spaces", b.Space, "tasks", b.Task, "artifacts"), token, first(v["request-id"], host.ID()), pos[0])
	case "claim":
		if b.State != "attached" || b.Task != "" || !localSessionID.MatchString(pos[0]) {
			return nil, errors.New("session unavailable for claim")
		}
		if b.PendingClaim == "" {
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
			return nil, err
		}
		task, _ := result["task_id"].(string)
		claim, _ := result["claim_id"].(string)
		if task != b.PendingClaim || !localSessionID.MatchString(claim) {
			return nil, errors.New("claim binding mismatch")
		}
		b.Task, b.Claim, b.Seq = task, claim, 0
		if _, err = creds(true); err != nil {
			return nil, err
		}
		b.PendingClaim, b.ClaimRequest = "", ""
		if err = save(); err != nil {
			return nil, err
		}
		return result, nil
	case "report":
		if b.Task == "" || b.Claim == "" {
			return nil, errors.New("no task claimed")
		}
		kind := pos[0]
		if kind != "result" && kind != "progress" && kind != "blocked" {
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
			if v["evidence"] != "" {
				raw := json.RawMessage(v["evidence"])
				if !json.Valid(raw) {
					return nil, flag.ErrHelp
				}
				payload["evidence"] = raw
			} else if kind == "result" {
				state := first(v["state"], "succeeded")
				if state != "succeeded" && state != "failed" && state != "cancelled" {
					return nil, flag.ErrHelp
				}
				payload["evidence"] = map[string]string{"state": state}
			}
			b.Pending, err = json.Marshal(payload)
			if err != nil {
				return nil, err
			}
			if err = save(); err != nil {
				return nil, err
			}
		}
		token, err := creds(true)
		if err != nil {
			return nil, err
		}
		result, err := collabRequest(ctx, client, http.MethodPost, daemon.Route("spaces", b.Space, "tasks", b.Task, "reports"), token, payload)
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
	token, err := creds(false)
	if err != nil {
		return nil, err
	}
	switch name {
	case "inbox":
		return readCooperativeInbox(ctx, client, worker, token, dir, &b, save)
	case "context":
		return collabRequest(ctx, client, http.MethodGet, base, token, nil)
	case "ask-router":
		return collabRequest(ctx, client, http.MethodPost, base+"/questions", token, map[string]any{"request_id": host.ID(), "text": pos[0]})
	case "detach":
		if b.PendingClaim != "" {
			return nil, errors.New("claim response is pending")
		}
		out, err := collabRequest(ctx, client, http.MethodPost, worker+"/detach", token, map[string]any{"request_id": b.Request + ":detach"})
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

func bindingView(b sessionBinding) map[string]any {
	return map[string]any{"session_id": b.Session, "space_id": b.Space, "worker_id": b.Worker, "state": b.State, "attach_mode": b.Mode}
}

func readCooperativeInbox(ctx context.Context, client *daemon.HTTP, worker, token, dir string, b *sessionBinding, save func() error) (map[string]any, error) {
	messages := []any{}
	for {
		path := worker + "/inbox?after=" + strconv.FormatInt(b.Cursor, 10)
		out, err := collabRequest(ctx, client, http.MethodGet, path, token, nil)
		if err != nil {
			return nil, err
		}
		cursor, ok := out["next_cursor"].(json.Number)
		if !ok {
			return nil, errors.New("inbox cursor missing")
		}
		next, err := cursor.Int64()
		if err != nil || next < b.Cursor || next == b.Cursor && out["has_more"] == true {
			return nil, errors.New("invalid inbox cursor")
		}
		batch, _ := out["messages"].([]any)
		// The page is durable before acknowledging messages or committing its cursor.
		if err = privatefs.WriteJSON(filepath.Join(dir, "inbox-"+strconv.FormatInt(next, 10)+".json"), out); err != nil {
			return nil, err
		}
		for _, item := range batch {
			row, ok := item.(map[string]any)
			if !ok {
				return nil, errors.New("invalid inbox message")
			}
			id, _ := row["work_id"].(string)
			if !localSessionID.MatchString(id) {
				return nil, errors.New("invalid inbox message ID")
			}
			_, err = collabRequest(ctx, client, http.MethodPost, worker+"/inbox/"+id+"/ack", token, map[string]any{"request_id": "inbox:" + id})
			if err != nil {
				return nil, err
			}
		}
		b.Cursor = next
		if err = save(); err != nil {
			return nil, err
		}
		messages = append(messages, batch...)
		if out["has_more"] != true {
			out["messages"] = messages
			return out, nil
		}
	}
}
