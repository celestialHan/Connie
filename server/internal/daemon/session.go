package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"

	"connie/server/internal/host"
	"connie/server/internal/localstore"
)

type sessionCommand struct {
	Op           string `json:"op"`
	Mode         string `json:"mode"`
	Worker       string `json:"worker_id"`
	CWD          string `json:"cwd"`
	Space        string `json:"space_id"`
	Session      string `json:"session_id"`
	Request      string `json:"request_id"`
	Registration string `json:"registration"`
	Goal         string `json:"goal"`
	Name         string `json:"display_name"`
	Task         string `json:"task_id"`
}

type membership struct {
	worker
	Epoch int64  `json:"membership_epoch"`
	Mode  string `json:"attach_mode"`
	Hash  string `json:"registration_hash,omitempty"`
}

var sessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)
var registrationID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (d *Daemon) coop(ctx context.Context, c sessionCommand) (any, error) {
	if !sessionID.MatchString(c.Session) || !registrationID.MatchString(c.Registration) {
		return nil, host.ErrBinding
	}
	hash := digest([]byte(c.Registration))
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.ready.Load() {
		return nil, host.ErrUnavailable
	}
	var saved membership
	var found bool
	err := d.Store.Transaction(func(t *localstore.Tx) error {
		var err error
		found, err = t.Get(localstore.Sessions, "cooperative:"+c.Session, &saved)
		return err
	})
	if err != nil {
		return nil, err
	}
	if found && (saved.Hash != hash || c.Space != "" && saved.Space != c.Space) {
		return nil, host.ErrBinding
	}
	switch c.Op {
	case "attach_cooperative", "start_cooperative":
		if c.Request == "" || !filepath.IsAbs(c.CWD) {
			return nil, host.ErrBinding
		}
		scope, _ := json.Marshal(object{"directories": []string{d.Workspace}, "actions": []string{"edit"}})
		if !scopeAllows(c.CWD, scope) {
			return nil, host.ErrBinding
		}
		space := c.Space
		if c.Op == "start_cooperative" {
			if c.Goal == "" {
				return nil, host.ErrBinding
			}
			if found {
				space = saved.Space
			} else {
				token, err := d.role(ctx, object{"role": "worker", "session_id": c.Session, "cwd": c.CWD, "create_request": c.Request, "scope": scope})
				if err != nil {
					return nil, err
				}
				var created struct {
					Space string `json:"space_id"`
				}
				if err = d.asRole(ctx, token, http.MethodPost, Route("spaces"), c.Request, object{"goal": c.Goal, "scope": scope}, &created); err != nil {
					return nil, err
				}
				space = created.Space
			}
		}
		if !sessionID.MatchString(space) {
			return nil, host.ErrBinding
		}
		var member membership
		if err := d.post(ctx, Route("spaces", space, "cooperative-registrations"), c.Request+":attach", object{
			"session_id": c.Session, "cwd": c.CWD, "registration_hash": hash, "display_name": c.Name,
		}, &member); err != nil {
			return nil, err
		}
		if member.ID == "" || member.Space != space || member.Session != c.Session || member.Daemon != d.ID ||
			member.CWD != c.CWD || member.Mode != "cooperative" || member.Epoch < 1 {
			return nil, host.ErrBinding
		}
		member.Hash = hash
		if err := d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Sessions, "cooperative:"+c.Session, member) }); err != nil {
			return nil, err
		}
		if c.Op == "start_cooperative" {
			token, err := d.coopRole(ctx, member, "", "")
			if err != nil {
				return nil, err
			}
			if err = d.asRole(ctx, token, http.MethodPost, Route("spaces", space, "wake"), c.Request+":wake", object{}, nil); err != nil {
				return nil, err
			}
		}
		member.Hash = ""
		return member, nil
	case "member_credential":
		if !found {
			return nil, host.ErrBinding
		}
		token, err := d.coopRole(ctx, saved, "", "")
		return object{"token": token}, err
	case "claim_cooperative":
		if !found || !sessionID.MatchString(c.Task) || c.Request == "" {
			return nil, host.ErrBinding
		}
		token, err := d.coopRole(ctx, saved, "", "")
		if err != nil {
			return nil, err
		}
		base := Route("spaces", saved.Space, "workers", saved.ID)
		var inbox struct{ Items []taskData }
		if err = d.asRole(ctx, token, http.MethodGet, base+"/inbox", "", nil, &inbox); err != nil {
			return nil, err
		}
		permitted := false
		for _, item := range inbox.Items {
			if item.ID == c.Task && item.Worker == saved.ID && item.Space == saved.Space && scopeAllows(saved.CWD, item.Scope) {
				permitted = true
				break
			}
		}
		if !permitted {
			return nil, host.ErrBinding
		}
		var claim work
		if err = d.asRole(ctx, token, http.MethodPost, base+"/claims", c.Request, object{"task_id": c.Task}, &claim); err != nil {
			return nil, err
		}
		if claim.Claim == "" || claim.Task != c.Task || claim.Session != saved.Session {
			return nil, host.ErrBinding
		}
		return claim, nil
	case "task_credential":
		if !found || !sessionID.MatchString(c.Task) || !sessionID.MatchString(c.Request) {
			return nil, host.ErrBinding
		}
		token, err := d.coopRole(ctx, saved, c.Task, c.Request)
		return object{"token": token}, err
	default:
		return nil, errors.New("unknown session operation")
	}
}

func (d *Daemon) coopRole(ctx context.Context, w membership, task, claim string) (string, error) {
	fields := object{"role": "worker", "attach_mode": "cooperative", "worker_id": w.ID, "space_id": w.Space, "session_id": w.Session,
		"membership_epoch": w.Epoch, "registration_hash": w.Hash}
	if task != "" {
		fields["task_id"], fields["claim_id"] = task, claim
	}
	return d.role(ctx, fields)
}

func (d *Daemon) startControlled(ctx context.Context, c sessionCommand) (any, error) {
	if !sessionID.MatchString(c.Session) || c.Goal == "" || c.Request == "" {
		return nil, host.ErrBinding
	}
	wh, ok := d.Host.(workerHost)
	if !ok {
		return nil, host.ErrUnavailable
	}
	proof, secret, err := wh.Attachment(c.Session)
	if err != nil || !proof.Verified || proof.Session != c.Session || !wh.WithinWorkspace(proof.CWD) {
		return nil, host.ErrBinding
	}
	scope, _ := json.Marshal(object{"directories": []string{d.Workspace}, "actions": []string{"edit"}})
	space := proof.Space
	if space == "" {
		token, err := d.role(ctx, object{"role": "worker", "session_id": c.Session, "cwd": proof.CWD, "create_request": c.Request, "scope": scope})
		if err != nil {
			return nil, err
		}
		var created struct {
			Space string `json:"space_id"`
		}
		if err = d.asRole(ctx, token, http.MethodPost, Route("spaces"), c.Request, object{"goal": c.Goal, "scope": scope}, &created); err != nil {
			return nil, err
		}
		space = created.Space
	}
	member, err := d.attachment(ctx, space, c.Request+":attach", c.Session, scope)
	if err != nil {
		return nil, err
	}
	token, err := d.role(ctx, object{"role": "worker", "space_id": space, "session_id": c.Session, "cwd": proof.CWD, "attach_proof_hash": digest([]byte(secret))})
	if err != nil {
		return nil, err
	}
	if err = d.asRole(ctx, token, http.MethodPost, Route("spaces", space, "wake"), c.Request+":wake", object{}, nil); err != nil {
		return nil, err
	}
	return object{"space_id": space, "worker_id": member.ID, "session_id": c.Session, "state": "wake_accepted", "attach_mode": "controlled"}, nil
}

func (d *Daemon) controlledSession(ctx context.Context, c sessionCommand) (any, error) {
	if !sessionID.MatchString(c.Session) || !sessionID.MatchString(c.Space) || c.Worker == "" {
		return nil, host.ErrBinding
	}
	w, found, err := d.worker(c.Worker)
	if err != nil {
		return nil, err
	}
	if !found || w.Session != c.Session || w.Space != c.Space {
		return nil, host.ErrBinding
	}
	runtime, ok := d.Host.(interface {
		WorkerGrant(string) (host.Evidence, string, error)
	})
	if !ok {
		return nil, host.ErrUnavailable
	}
	proof, secret, err := runtime.WorkerGrant(c.Session)
	if err != nil || !proof.Verified || proof.CWD != w.CWD || proof.Space != w.Space || secret == "" {
		return nil, host.ErrBinding
	}
	token, err := d.role(ctx, object{"role": "worker", "space_id": w.Space, "session_id": w.Session, "cwd": w.CWD, "attach_proof_hash": digest([]byte(secret))})
	if err != nil {
		return nil, err
	}
	path := Route("spaces", w.Space)
	var result json.RawMessage
	switch c.Op {
	case "controlled_context":
		err = d.asRole(ctx, token, http.MethodGet, path, "", nil, &result)
	case "controlled_question":
		if c.Goal == "" || c.Request == "" {
			return nil, host.ErrBinding
		}
		err = d.asRole(ctx, token, http.MethodPost, path+"/questions", c.Request, object{"text": c.Goal}, &result)
	case "detach_controlled":
		if c.Request == "" {
			return nil, host.ErrBinding
		}
		detach := Route("spaces", w.Space, "workers", w.ID, "detach")
		var reply struct{ State string }
		if err = d.asRole(ctx, token, http.MethodPost, detach, c.Request, object{}, &reply); err != nil {
			return nil, err
		}
		if reply.State != "detached" && reply.State != "detaching" {
			return nil, host.ErrBinding
		}
		w.State = reply.State
		err = d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Worker, w.ID, w) })
		return object{"worker_id": w.ID, "state": w.State, "attach_mode": "controlled"}, err
	default:
		return nil, host.ErrUnavailable
	}
	return result, err
}
