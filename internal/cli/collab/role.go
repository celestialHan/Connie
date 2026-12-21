package collab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	agentruntime "connie/internal/daemon/runtime"
	"connie/internal/identity"
	"connie/internal/serverapi"
)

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

func resolveRoleSession(name string, v map[string]string) (roleSession, string, error) {
	var session roleSession
	if raw := os.Getenv("CONNIE_SESSION"); raw != "" {
		if len(raw) > 64*1024 || json.Unmarshal([]byte(raw), &session) != nil {
			return session, "", flag.ErrHelp
		}
	}
	if v["session"] != "" && v["session"] != session.Session {
		return session, "", errors.New("role session mismatch")
	}
	space := cmp.Or(v["space"], session.Space, os.Getenv("CONNIE_SPACE_ID"))
	if space == "" {
		if name == "send" {
			return session, "", flag.ErrHelp
		}
		return session, "", errors.New("space required")
	}
	return session, space, nil
}

func (conn connection) roleCommand(ctx context.Context, cmd Request) (map[string]any, error) {
	name, v := cmd.Name, cmd.Options
	session, space, err := resolveRoleSession(name, v)
	if err != nil {
		return nil, err
	}
	base := serverapi.Route("spaces", space)
	task := cmp.Or(v["task"], session.Task, os.Getenv("CONNIE_TASK_ID"))
	taskPath := serverapi.Route("spaces", space, "tasks", task)
	switch name {
	case "space view", "context":
		return conn.get(base)
	case "inbox":
		return serverapi.ReadInbox(base+"/inbox", v["ack"], v["item"], v["after"], cmd.ackMore, conn.send)
	case "workers list":
		return conn.get(base + "/workers")
	case "collab log":
		return conn.log(base, v)
	case "artifacts list":
		return conn.get(base + "/artifacts")
	case "collab finish":
		if v["summary"] == "" {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], base+"/finish", map[string]any{"summary": v["summary"]})
	case "worker spawn":
		if !agentruntime.Local().GetAgentTypeInfo(v["tool"]).SupportsControlled || v["role"] == "" || !filepath.IsAbs(v["cwd"]) || v["reason"] == "" {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], base+"/spawns", map[string]any{"role": v["role"], "cwd": v["cwd"], "tool": v["tool"], "reason": v["reason"]})
	case "dispatch":
		if v["worker"] == "" || v["instruction"] == "" || !conn.managedRouter && len(session.Scope) == 0 {
			return nil, flag.ErrHelp
		}
		body := map[string]any{"worker_id": v["worker"], "instruction": v["instruction"]}
		if !conn.managedRouter {
			body["scope"] = session.Scope
		}
		return conn.post(v["request-id"], base+"/tasks", body)
	case "steer":
		if task == "" || v["instruction"] == "" {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], taskPath+"/steer", map[string]any{"instruction": v["instruction"]})
	case "cancel":
		if task == "" || v["reason"] == "" {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], taskPath+"/cancel", map[string]any{"reason": v["reason"]})
	case "decision request":
		if v["question"] == "" {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], base+"/decisions", map[string]any{"question": v["question"]})
	case "reply":
		if v["message"] == "" || v["text"] == "" {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], serverapi.Route("spaces", space, "messages", v["message"], "replies"), map[string]any{"text": v["text"]})
	case "send":
		path := base + "/router/messages"
		if cmd.Role == "router" && v["target"] == "user" {
			path = base + "/user/messages"
		} else if cmd.Role == "router" {
			path = serverapi.Route("spaces", space, "workers", v["target"], "messages")
		}
		return conn.post(v["request-id"], path, serverapi.MessagePayload(v["text"], v["reply-to"]))
	case "detach":
		worker := cmp.Or(session.Worker, os.Getenv("CONNIE_WORKER_ID"))
		if worker == "" {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], serverapi.Route("spaces", space, "workers", worker, "detach"), map[string]any{})
	case "report":
		return conn.report(task, taskPath, session, v, cmd.Positional[0])
	case "artifact add":
		if task == "" {
			return nil, flag.ErrHelp
		}
		return serverapi.PublishArtifact(ctx, conn.client, taskPath+"/artifacts", conn.token, cmp.Or(v["request-id"], identity.ID()), cmd.Home, cmd.Positional[0])
	default:
		return nil, &serverapi.HTTPError{Status: 409, Code: "not_ready"}
	}
}

func (conn connection) log(base string, v map[string]string) (map[string]any, error) {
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
	return conn.get(path)
}

func (conn connection) report(task, taskPath string, session roleSession, v map[string]string, kind string) (map[string]any, error) {
	var err error
	seq := session.Sequence
	if v["seq"] != "" {
		seq, err = strconv.ParseInt(v["seq"], 10, 64)
	}
	if task == "" || err != nil || seq < 1 || !serverapi.ValidReportKind(kind) {
		return nil, flag.ErrHelp
	}
	evidence := session.Evidence
	if v["evidence"] != "" {
		evidence = json.RawMessage(v["evidence"])
	}
	payload := map[string]any{"seq": seq, "kind": kind}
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
	return conn.post(v["request-id"], taskPath+"/reports", payload)
}
