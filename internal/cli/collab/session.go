package collab

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"

	agentruntime "connie/internal/daemon/runtime"
	"connie/internal/identity"
	"connie/internal/infra/privatefs"
	"connie/internal/ipc"
	"connie/internal/protocol"
	"connie/internal/runtime"
	"connie/internal/serverapi"
)

func resolveLocalSession(name, role, token string, v map[string]string) bool {
	if name != "send" && role == "worker" && token == "" &&
		cmp.Or(v["session"], os.Getenv("CONNIE_SESSION_ID")) == "" {
		id, agentType := agentruntime.Local().DetectSession(os.Getenv)
		if id != "" {
			v["session"] = id
			if v["tool"] == "" {
				v["tool"] = agentType
			}
		}
	}
	return name == "attach" || name == "collab start" || name == "claim" ||
		name == "inbox" && role == "worker" ||
		role == "worker" && token == "" && cmp.Or(v["session"], os.Getenv("CONNIE_SESSION_ID")) != ""
}

func sessionRequest(cmd Request) ipc.SessionRequest {
	name, v, pos := cmd.Name, cmd.Options, cmd.Positional
	r := ipc.SessionRequest{
		Operation: name, Session: v["session"], Space: v["space"], RequestID: v["request-id"],
		Mode: v["mode"], AgentType: v["tool"], CWD: v["cwd"], Name: v["name"], ProjectName: v["project-name"],
		Target: v["target"], Text: v["text"], ReplyTo: v["reply-to"],
		Ack: v["ack"], AckMore: cmd.ackMore, Item: v["item"], After: v["after"],
		Task: v["task"], Seq: v["seq"], Summary: v["summary"], Evidence: v["evidence"], Outcome: v["outcome"], State: v["state"],
	}
	switch name {
	case "claim":
		r.Task = pos[0]
	case "artifact add":
		r.File = pos[0]
	case "report":
		r.Kind = pos[0]
	}
	return r
}

func sendSessionID() string {
	if id := os.Getenv("CONNIE_SESSION_ID"); id != "" {
		return id
	}
	id, _ := agentruntime.Local().DetectSession(os.Getenv)
	return id
}

// Resolve process-local context before crossing the socket. The Daemon's
// current directory and Agent environment belong to a different process.
func prepareSession(r *ipc.SessionRequest) error {
	r.Session = cmp.Or(r.Session, os.Getenv("CONNIE_SESSION_ID"))
	switch r.Operation {
	case "attach", "collab start":
		if r.CWD == "" {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			r.CWD = cwd
		}
		if r.Name == "" {
			r.Name, _ = protocol.NormalizeDisplayName(agentruntime.Local().GetCurrentSessionTitle(r.AgentType))
		}
	case "artifact add":
		file, err := filepath.Abs(r.File)
		if err != nil {
			return err
		}
		r.File = file
	}
	return nil
}

func callSession(ctx context.Context, current runtime.Instance, r ipc.SessionRequest) (map[string]any, error) {
	if err := prepareSession(&r); err != nil {
		return nil, err
	}
	id, err := identity.Read(current.Home)
	if err != nil {
		return nil, err
	}
	r.Origin = current.Origin()
	out, err := ipc.CallSession(ctx, current.Socket(), id.User, r)
	var fault *ipc.ResponseError
	if errors.As(err, &fault) {
		switch fault.Code {
		case "invalid_options":
			return nil, serverapi.ErrInvalidInput
		case "locked":
			return nil, privatefs.ErrLocked
		}
	}
	return out, err
}
