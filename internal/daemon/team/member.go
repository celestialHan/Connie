package team

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/identity"
	"connie/internal/serverapi"
)

var ErrSessionNotFound = errors.New("local session not found")

func (d *service) AttachSession(ctx context.Context, registration model.Registration) (*model.SessionBinding, error) {
	return d.registerSession(ctx, registration, "")
}

func (d *service) StartProject(ctx context.Context, registration model.Registration, projectName string) (*model.SessionBinding, error) {
	if projectName == "" {
		return nil, serverapi.ErrInvalidInput
	}
	return d.registerSession(ctx, registration, projectName)
}

func (d *service) registerSession(ctx context.Context, registration model.Registration, projectName string) (*model.SessionBinding, error) {
	if registration.Session == "" {
		registration.Session = "cs_" + identity.ID()
	}
	var result *model.SessionBinding
	err := d.withBinding(registration.SessionRef, allowRegistration, func(b store.Binding) error {
		if _, err := d.attach(ctx, &b, registration, projectName, nil); err != nil {
			return err
		}
		result = bindingView(b)
		return nil
	})
	return result, err
}

func (d *service) DetachSession(ctx context.Context, ref model.SessionRef) (*model.SessionBinding, error) {
	var result *model.SessionBinding
	err := d.withBinding(ref, allowDetached, func(b store.Binding) error {
		var err error
		result, err = d.detachSession(ctx, b)
		return err
	})
	return result, err
}

type LocalSession struct {
	runtime.Candidate
	Availability string `json:"availability"`
}

func (d *service) readHistory() (runtime.Selection, error) {
	return managed.ReadHistory(d.home)
}

func (d *service) discoverSessions(ctx context.Context) ([]runtime.Candidate, error) {
	if d.ready == nil || !d.ready() {
		return nil, runtime.ErrUnavailable
	}
	history, err := d.readHistory()
	if err != nil {
		return nil, runtime.ErrUnavailable
	}
	items, err := runtime.Local().DiscoverSessions(ctx, runtime.SessionQuery{History: history})
	if err != nil {
		return nil, runtime.ErrUnavailable
	}
	return items, nil
}

func (d *service) ListLocalSessions(ctx context.Context, space string) ([]LocalSession, error) {
	items, err := d.discoverSessions(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]LocalSession, 0, len(items))
	for _, candidate := range items {
		list = append(list, LocalSession{Candidate: candidate,
			Availability: d.sessionAvailability(ctx, space, candidate.ID)})
	}
	return list, nil
}

// Discover again at attach time. Only the local runtime can supply the
// directory and agent type for a session selected by a remote user.
func (d *service) AttachLocalSession(ctx context.Context, space, sessionID string) (model.Worker, error) {
	items, err := d.discoverSessions(ctx)
	if err != nil {
		return model.Worker{}, err
	}
	for _, candidate := range items {
		if candidate.ID == sessionID {
			return d.attachDiscoveredSession(ctx, space, candidate)
		}
	}
	return model.Worker{}, ErrSessionNotFound
}

type memberRecord struct {
	model.Worker
	Epoch     int64  `json:"membership_epoch"`
	Mode      string `json:"attach_mode"`
	Hash      string `json:"registration_hash,omitempty"`
	AgentType string `json:"tool,omitempty"`
}

var cooperativeSessionID = regexp.MustCompile(`^cs_[A-Za-z0-9_-]{1,80}$`)
var registrationID = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Only registration can replace a detached member. All other operations
// require the exact registration, space and membership epoch.
func (d *service) loadMember(ctx context.Context, c store.Binding, register bool) (memberRecord, bool, error) {
	if !cooperativeSessionID.MatchString(c.Session) || !registrationID.MatchString(c.Registration) {
		return memberRecord{}, false, runtime.ErrBinding
	}
	hash := auth.Digest([]byte(c.Registration))

	if d.ready == nil || !d.ready() {
		return memberRecord{}, false, runtime.ErrUnavailable
	}
	var saved memberRecord
	var found bool
	err := d.store.Transaction(func(t *store.Tx) error {
		var err error
		found, err = t.Get(store.Sessions, "cooperative:"+c.Session, &saved)
		return err
	})
	if err != nil {
		return memberRecord{}, false, err
	}
	if found && saved.Hash != hash {
		if !register {
			return memberRecord{}, false, runtime.ErrBinding
		}
		prior, err := d.membership(ctx, saved)
		if err != nil {
			return memberRecord{}, false, err
		}
		if prior.State != "detached" {
			return memberRecord{}, false, runtime.ErrBinding
		}
		found = false
	}
	if found && c.Space != "" && saved.Space != c.Space {
		return memberRecord{}, false, runtime.ErrBinding
	}
	if !register &&
		(!found || saved.Space != c.Space || saved.Epoch < 1 || c.Epoch != saved.Epoch) {
		return memberRecord{}, false, runtime.ErrBinding
	}
	return saved, found, nil
}

// Only local discovery may supply a title. Never trust a session name from IPC.
func (d *service) register(ctx context.Context, c store.Binding, projectName, title string) (memberRecord, error) {
	saved, found, err := d.loadMember(ctx, c, true)
	if err != nil {
		return memberRecord{}, err
	}
	hash := auth.Digest([]byte(c.Registration))
	env := runtime.Local()
	agentType := env.GetAgentTypeInfo(c.AgentType).Name
	if c.Request == "" || !filepath.IsAbs(c.CWD) || agentType == "" {
		return memberRecord{}, runtime.ErrBinding
	}
	scopeJSON, _ := json.Marshal(object{"directories": []string{d.workspace}, "actions": []string{"edit"}})
	scope := json.RawMessage(scopeJSON)
	if info, err := os.Stat(c.CWD); err != nil || !info.IsDir() {
		return memberRecord{}, runtime.ErrBinding
	}
	space := c.Space
	if projectName != "" {
		if found {
			space = saved.Space
		} else {
			token, err := d.client.Role(ctx, object{"role": "worker", "session_id": c.Session, "cwd": c.CWD, "create_request": c.Request, "scope": scope})
			if err != nil {
				return memberRecord{}, err
			}
			var created struct {
				Space string `json:"space_id"`
			}
			if err := d.client.AsRole(ctx, token, http.MethodPost, serverapi.Route("spaces"), c.Request, object{"name": projectName, "scope": scope}, &created); err != nil {
				return memberRecord{}, err
			}
			space = created.Space
		}
	}
	if !serverapi.ValidID(space) {
		return memberRecord{}, runtime.ErrBinding
	}
	var member memberRecord
	registration := object{
		"session_id": c.Session, "cwd": c.CWD, "registration_hash": hash, "display_name": c.Name,
	}
	if title != "" {
		registration["session_name"] = title
	}
	if agentType != runtime.DefaultAgentType {
		registration["tool"] = agentType
	}
	if err := d.client.Post(ctx, serverapi.Route("spaces", space, "cooperative-registrations"), c.Request+":attach", registration, &member); err != nil {
		return memberRecord{}, err
	}
	if member.ID == "" || member.Space != space || member.Session != c.Session || member.State != "attached" ||
		member.CWD != c.CWD || member.Mode != "cooperative" || member.Epoch < 1 || env.GetAgentTypeInfo(member.AgentType).Name != agentType {
		return memberRecord{}, runtime.ErrBinding
	}
	member.Hash = hash
	if err := d.store.Transaction(func(t *store.Tx) error { return t.Save(store.Sessions, "cooperative:"+c.Session, member) }); err != nil {
		return memberRecord{}, err
	}
	member.Hash = ""
	return member, nil
}

func (d *service) membership(ctx context.Context, saved memberRecord) (memberRecord, error) {
	var current memberRecord
	err := d.client.Post(ctx, serverapi.Route("spaces", saved.Space, "cooperative-membership"), identity.ID(), object{
		"session_id": saved.Session, "membership_epoch": saved.Epoch, "registration_hash": saved.Hash,
	}, &current)
	if err != nil {
		return memberRecord{}, err
	}
	if current.ID != saved.ID || current.Space != saved.Space || current.Session != saved.Session ||
		current.Epoch != saved.Epoch || current.Mode != "cooperative" {
		return memberRecord{}, runtime.ErrBinding
	}
	return current, nil
}

func (d *service) sessionAvailability(ctx context.Context, space, sessionID string) string {
	lock := d.sessions.TrySession(space, sessionID)
	if lock == nil {
		return "bound_to_other"
	}
	defer lock.ReleaseSession()
	binding, err := d.store.ReadBinding(d.home, d.client.ID, sessionID)
	if err != nil {
		return "bound_to_other"
	}
	if binding.Session == "" || binding.State == "detached" {
		return "available"
	}
	if (binding.State == "attached" || binding.State == "detaching") && binding.Session == sessionID {
		member, err := d.localBindingMembership(ctx, binding)
		if err == nil && member.State == "detached" {
			return "available"
		}
	}
	if binding.Space == space {
		if binding.State == "pending_attach" {
			return "available"
		}
		return "attached_to_current"
	}
	return "bound_to_other"
}

func (d *service) localBindingMembership(ctx context.Context, binding store.Binding) (memberRecord, error) {
	if d.store == nil || d.client.HTTP == nil || binding.Origin != d.client.HTTP.Origin() || binding.Mode != "cooperative" {
		return memberRecord{}, runtime.ErrBinding
	}
	saved, _, err := d.loadMember(ctx, binding, false)
	if err != nil {
		return memberRecord{}, err
	}
	return d.membership(ctx, saved)
}

func (d *service) attachDiscoveredSession(ctx context.Context, space string, candidate runtime.Candidate) (model.Worker, error) {
	lock := d.sessions.TrySession(space, candidate.ID)
	if lock == nil {
		return model.Worker{}, runtime.ErrBusy
	}
	defer lock.ReleaseSession()
	binding, err := d.store.ReadBinding(d.home, d.client.ID, candidate.ID)
	if err != nil {
		return model.Worker{}, err
	}
	r := model.Registration{SessionRef: model.SessionRef{Space: space, Session: candidate.ID}, CWD: candidate.CWD, AgentType: candidate.AgentType, Name: candidate.Name}
	member, err := d.attach(ctx, &binding, r, "", &candidate)
	if err != nil {
		return model.Worker{}, err
	}
	member.Worker.Epoch = member.Epoch
	return member.Worker, nil
}

// Both entry points reserve the same session before registration. Only local
// discovery may provide a native title or schedule pull-only onboarding.
func (d *service) attach(ctx context.Context, b *store.Binding, r model.Registration, projectName string, candidate *runtime.Candidate) (memberRecord, error) {
	env := runtime.Local()
	typeInfo := env.GetAgentTypeInfo(r.AgentType)
	if !cooperativeSessionID.MatchString(r.Session) || typeInfo.Name == "" || !filepath.IsAbs(r.CWD) {
		return memberRecord{}, serverapi.ErrInvalidInput
	}
	if b.Session != "" && (b.Session != r.Session || b.Mode != "cooperative" || b.Origin != d.client.HTTP.Origin() || r.AgentType != "" && env.GetAgentTypeInfo(b.AgentType).Name != typeInfo.Name) {
		return memberRecord{}, runtime.ErrBinding
	}
	start := projectName != ""
	if !start && !serverapi.ValidID(r.Space) {
		return memberRecord{}, serverapi.ErrInvalidInput
	}
	if b.State == "attached" || b.State == "detaching" {
		member, err := d.localBindingMembership(ctx, *b)
		if err != nil {
			return memberRecord{}, err
		}
		switch {
		case member.State == "detached":
			b.State = "detached"
		case !start && member.State == "attached" && member.Space == r.Space && b.CWD == r.CWD:
			if candidate == nil || candidate.Title == "" {
				return member, nil
			}
		default:
			return memberRecord{}, runtime.ErrBusy
		}
	}
	if b.Session == "" || b.State == "detached" {
		*b = store.Binding{Session: r.Session, Space: r.Space, Origin: d.client.HTTP.Origin(), CWD: r.CWD,
			Name: cmp.Or(r.Name, b.Name, r.Session), Mode: "cooperative", State: "pending_attach", AgentType: typeInfo.Name,
			Registration: identity.ID() + identity.ID(), Request: cmp.Or(r.RequestID, identity.ID())}
		if err := d.store.SaveBinding(d.client.ID, *b); err != nil {
			return memberRecord{}, err
		}
	}
	if (b.State != "pending_attach" && b.State != "attached") || b.Space != r.Space || b.CWD != r.CWD {
		return memberRecord{}, runtime.ErrBusy
	}
	c := *b
	var title string
	if candidate != nil {
		title = candidate.Title
		if title != "" && b.State == "attached" {
			c.Request = identity.ID()
		}
	}
	member, err := d.register(ctx, c, projectName, title)
	if err != nil {
		return memberRecord{}, err
	}

	if candidate != nil && (b.Worker != member.ID || b.Epoch != member.Epoch) {
		b.GuidancePending = !typeInfo.SupportsReminder
	}
	b.Space, b.Worker, b.Epoch, b.State = member.Space, member.ID, member.Epoch, member.State
	return member, d.store.SaveBinding(d.client.ID, *b)
}
