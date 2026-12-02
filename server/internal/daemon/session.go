package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"connie/server/internal/host"
	"connie/server/internal/localsession"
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
	Epoch        string `json:"membership_epoch"`
	Refresh      bool   `json:"refresh"`
	Tool         string `json:"tool"`
	NativeThread string `json:"native_thread_id"`
	discovered   bool
}

type membership struct {
	worker
	Epoch        int64  `json:"membership_epoch"`
	Mode         string `json:"attach_mode"`
	Hash         string `json:"registration_hash,omitempty"`
	Tool         string `json:"tool,omitempty"`
	Eligible     bool   `json:"execution_eligible"`
	NativeThread string `json:"native_thread_id,omitempty"`
}

var sessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)
var cooperativeSessionID = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,80}$`)
var registrationID = regexp.MustCompile(`^[a-f0-9]{64}$`)

type claimNotSent struct{ cause error }

func (e *claimNotSent) Error() string { return e.cause.Error() }
func (e *claimNotSent) Unwrap() error { return e.cause }

func (d *Daemon) coop(ctx context.Context, c sessionCommand) (value any, resultErr error) {
	sent := false
	if c.Op == "claim_cooperative" {
		defer func() {
			if resultErr != nil && !sent {
				resultErr = &claimNotSent{cause: resultErr}
			}
		}()
	}
	if !cooperativeSessionID.MatchString(c.Session) || !registrationID.MatchString(c.Registration) {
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
	if found && saved.Hash != hash {
		if c.Op != "attach_cooperative" && c.Op != "start_cooperative" {
			return nil, host.ErrBinding
		}
		prior, err := d.cooperativeMembership(ctx, saved)
		if err != nil {
			return nil, err
		}
		if prior.State != "detached" {
			return nil, host.ErrBinding
		}
		found = false
	}
	if found && c.Space != "" && saved.Space != c.Space {
		return nil, host.ErrBinding
	}
	if c.Op != "attach_cooperative" && c.Op != "start_cooperative" &&
		(!found || saved.Space != c.Space || saved.Epoch < 1 || c.Epoch != strconv.FormatInt(saved.Epoch, 10)) {
		return nil, host.ErrBinding
	}
	switch c.Op {
	case "attach_cooperative", "start_cooperative":
		tool := localsession.Tool(c.Tool)
		if c.Request == "" || !filepath.IsAbs(c.CWD) || tool == "" {
			return nil, host.ErrBinding
		}
		scopeJSON, _ := json.Marshal(object{"directories": []string{d.Workspace}, "actions": []string{"edit"}})
		scope := json.RawMessage(scopeJSON)
		if info, err := os.Stat(c.CWD); err != nil || !info.IsDir() || !c.discovered && !scopeAllows(c.CWD, scope) {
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
		registration := object{
			"session_id": c.Session, "cwd": c.CWD, "registration_hash": hash, "display_name": c.Name,
		}
		if tool != "codex" {
			registration["tool"] = tool
		}
		if err := d.post(ctx, Route("spaces", space, "cooperative-registrations"), c.Request+":attach", registration, &member); err != nil {
			return nil, err
		}
		if member.ID == "" || member.Space != space || member.Session != c.Session || member.State != "attached" ||
			member.CWD != c.CWD || member.Mode != "cooperative" || member.Epoch < 1 || localsession.Tool(member.Tool) != tool {
			return nil, host.ErrBinding
		}
		member.Hash = hash
		if found {
			member.NativeThread = saved.NativeThread
		}
		if err := d.Store.Transaction(func(t *localstore.Tx) error { return t.Save(localstore.Sessions, "cooperative:"+c.Session, member) }); err != nil {
			return nil, err
		}
		member.Hash = ""
		return member, nil
	case "cooperative_status":
		return d.cooperativeMembership(ctx, saved)
	case "link_codex_thread":
		if localsession.Tool(saved.Tool) != "codex" || d.codexHome == "" ||
			len(saved.Session) != len("cs_")+32 || len(c.NativeThread) != 36 {
			return nil, host.ErrBinding
		}
		if saved.NativeThread == c.NativeThread {
			return object{"state": "linked"}, nil
		}
		if saved.NativeThread != "" {
			return nil, host.ErrBinding
		}
		current, err := d.cooperativeMembership(ctx, saved)
		if err != nil || current.State != "attached" {
			return nil, host.ErrBinding
		}
		match := localsession.CodexThreads(ctx, d.codexHome, map[string]string{c.NativeThread: saved.CWD})
		if match[c.NativeThread] == "" {
			return nil, host.ErrBinding
		}
		saved.NativeThread = c.NativeThread
		return object{"state": "linked"}, d.Store.Transaction(func(t *localstore.Tx) error {
			return t.Save(localstore.Sessions, "cooperative:"+saved.Session, saved)
		})
	case "member_credential":
		return d.coopRole(ctx, saved, "", "", c.Refresh)
	case "claim_cooperative":
		if !sessionID.MatchString(c.Task) || c.Request == "" {
			return nil, host.ErrBinding
		}
		base := Route("spaces", saved.Space, "workers", saved.ID)
		prepare := Route("spaces", saved.Space, "tasks", c.Task, "cooperative-prepare")
		fields := object{"session_id": saved.Session, "membership_epoch": saved.Epoch, "registration_hash": saved.Hash}
		var check struct {
			CWD   string          `json:"cwd"`
			Scope json.RawMessage `json:"scope"`
			Grant json.RawMessage `json:"grant"`
		}
		if err = d.post(ctx, prepare, host.ID(), fields, &check); err != nil {
			return nil, err
		}
		if info, err := os.Stat(check.CWD); err != nil || !info.IsDir() || check.CWD != saved.CWD ||
			!scopeAllows(check.CWD, check.Scope) || !scopeAllows(check.CWD, check.Grant) {
			return nil, host.ErrBinding
		}
		fields["cwd"] = check.CWD
		if err = d.post(ctx, prepare, host.ID(), fields, nil); err != nil {
			return nil, err
		}
		var claim work
		for _, refresh := range []bool{false, true} {
			credential, err := d.coopRole(ctx, saved, "", "", refresh)
			if err != nil {
				return nil, err
			}
			sent = true
			err = d.asRole(ctx, credential.Token, http.MethodPost, base+"/claims", c.Request, object{"task_id": c.Task}, &claim)
			if !refresh && IsAuthRejection(err) {
				sent = false
				continue
			}
			if err != nil {
				return nil, err
			}
			break
		}
		if claim.Claim == "" || claim.Task != c.Task || claim.Session != saved.Session {
			return nil, host.ErrBinding
		}
		return claim, nil
	case "task_credential":
		if !sessionID.MatchString(c.Task) || !sessionID.MatchString(c.Request) {
			return nil, host.ErrBinding
		}
		return d.coopRole(ctx, saved, c.Task, c.Request, c.Refresh)
	default:
		return nil, errors.New("unknown session operation")
	}
}

func (d *Daemon) cooperativeMembership(ctx context.Context, saved membership) (membership, error) {
	var current membership
	err := d.post(ctx, Route("spaces", saved.Space, "cooperative-membership"), host.ID(), object{
		"session_id": saved.Session, "membership_epoch": saved.Epoch, "registration_hash": saved.Hash,
	}, &current)
	if err != nil {
		return membership{}, err
	}
	if current.ID != saved.ID || current.Space != saved.Space || current.Session != saved.Session ||
		current.Epoch != saved.Epoch || current.Mode != "cooperative" {
		return membership{}, host.ErrBinding
	}
	return current, nil
}

func (d *Daemon) coopRole(ctx context.Context, w membership, task, claim string, refresh bool) (credential, error) {
	fields := object{"role": "worker", "attach_mode": "cooperative", "space_id": w.Space, "session_id": w.Session,
		"membership_epoch": w.Epoch, "registration_hash": w.Hash}
	if task != "" {
		fields["task_id"], fields["claim_id"] = task, claim
	}
	return d.roleCredential(ctx, fields, refresh)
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
	scopeJSON, _ := json.Marshal(object{"directories": []string{d.Workspace}, "actions": []string{"edit"}})
	scope := json.RawMessage(scopeJSON)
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
	member, err := d.attachment(ctx, space, c.Request+":attach", c.Session, c.Name, scope)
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
	case "controlled_member_credential":
		return object{"token": token}, nil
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
