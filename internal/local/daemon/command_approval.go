package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/pkg/privatefs"
)

type passkeySetup struct {
	Hash    [32]byte
	Expires time.Time
}

// PrepareRouterPasskeySetup is a local CLI operation. The Router can read its
// filesystem, so the grant on disk contains only a hash of the secret.
func PrepareRouterPasskeySetup(home string) (string, error) {
	code := rand.Text()
	grant := passkeySetup{Hash: sha256.Sum256([]byte(code)), Expires: time.Now().Add(5 * time.Minute)}
	return code, privatefs.WriteJSON(filepath.Join(home, "run", "router-passkey-setup.json"), grant)
}

type approvalOwner struct {
	id         string
	credential []webauthn.Credential
}

func (u approvalOwner) WebAuthnID() []byte                         { return []byte(u.id) }
func (u approvalOwner) WebAuthnName() string                       { return "local-user" }
func (u approvalOwner) WebAuthnDisplayName() string                { return "Connie local owner" }
func (u approvalOwner) WebAuthnCredentials() []webauthn.Credential { return u.credential }

type routerCommandApproval struct {
	ID        string `json:"id"`
	Command   string `json:"command"`
	CWD       string `json:"cwd"`
	ExpiresAt int64  `json:"expires_at"`
	answer    chan bool
	ctx       context.Context
	challenge *webauthn.SessionData
	options   *protocol.CredentialAssertion
}

type routerApprovals struct {
	mu                   sync.Mutex
	keys                 *webauthn.WebAuthn
	owner                approvalOwner
	pending              map[string]*routerCommandApproval
	setupPath            string
	credentialPath       string
	registration         *webauthn.SessionData
	registrationID       string
	registrationApproval string
	registrationExpiry   time.Time
}

func newRouterApprovals(home, origin, owner string) *routerApprovals {
	addr, err := url.Parse(origin)
	if err != nil || addr.Scheme != "http" || addr.Port() == "" ||
		(addr.Hostname() != "127.0.0.1" && addr.Hostname() != "localhost" && addr.Hostname() != "::1") {
		return nil
	}
	keys, err := webauthn.New(&webauthn.Config{
		RPID: "localhost", RPDisplayName: "Connie",
		RPOrigins: []string{"http://localhost:" + addr.Port()},
	})
	if err != nil {
		return nil
	}
	a := &routerApprovals{
		keys: keys, owner: approvalOwner{id: owner}, pending: make(map[string]*routerCommandApproval),
		setupPath:      filepath.Join(home, "run", "router-passkey-setup.json"),
		credentialPath: filepath.Join(home, "config", "router-approval-passkey.json"),
	}
	var credential webauthn.Credential
	if err := privatefs.ReadJSON(a.credentialPath, &credential); err == nil {
		a.owner.credential = []webauthn.Credential{credential}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return a
}

func (a *routerApprovals) wait(ctx context.Context, space, command, cwd string) (bool, error) {
	if a == nil {
		return false, host.ErrUnavailable
	}
	deadline, _ := ctx.Deadline()
	req := &routerCommandApproval{
		ID: identity.ID(), Command: command, CWD: cwd, ExpiresAt: deadline.UnixMilli(),
		answer: make(chan bool, 1), ctx: ctx,
	}
	a.mu.Lock()
	if a.pending[space] != nil {
		a.mu.Unlock()
		return false, host.ErrBusy
	}
	a.pending[space] = req
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.pending[space] == req {
			delete(a.pending, space)
		}
		a.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case approved := <-req.answer:
		return approved && ctx.Err() == nil, nil
	}
}

type routerApprovalAction struct {
	Action       string          `json:"action"`
	ID           string          `json:"id"`
	Code         string          `json:"code"`
	Registration string          `json:"registration_id"`
	Credential   json.RawMessage `json:"credential"`
}

func (a *routerApprovals) control(space string, action routerApprovalAction) (any, int) {
	if a == nil {
		return object{"code": "unavailable"}, 503
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	req := a.pending[space]
	if action.Action == "status" {
		if req != nil && req.ctx.Err() != nil {
			req = nil
		}
		return object{"pending": req, "has_passkey": len(a.owner.credential) != 0}, 200
	}
	if req == nil || req.ID != action.ID || req.ctx.Err() != nil {
		return object{"code": "expired"}, 410
	}
	switch action.Action {
	case "setup_begin":
		return a.beginSetup(req, action.Code)
	case "setup_finish":
		return a.finishSetup(req, action)
	case "reject":
		delete(a.pending, space)
		req.answer <- false
		return object{"state": "rejected"}, 200
	case "approve_begin":
		if len(a.owner.credential) == 0 {
			return object{"code": "passkey_required"}, 409
		}
		if req.options != nil {
			return req.options, 200
		}
		options, session, err := a.keys.BeginLogin(a.owner, webauthn.WithUserVerification(protocol.VerificationRequired))
		if err != nil {
			return object{"code": "unavailable"}, 503
		}
		req.challenge, req.options = session, options
		return options, 200
	case "approve_finish":
		if req.challenge == nil {
			return object{"code": "expired"}, 410
		}
		assertion, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(action.Credential))
		if err != nil {
			return object{"code": "invalid_passkey"}, 403
		}
		verified, err := a.keys.ValidateLogin(a.owner, *req.challenge, assertion)
		if err != nil || verified.Authenticator.CloneWarning || req.ctx.Err() != nil {
			return object{"code": "invalid_passkey"}, 403
		}
		if err := a.saveCredential(verified); err != nil {
			return object{"code": "unavailable"}, 503
		}
		delete(a.pending, space)
		req.answer <- true
		return object{"state": "approved"}, 200
	default:
		return object{"code": "invalid_request"}, 400
	}
}

func (a *routerApprovals) beginSetup(req *routerCommandApproval, code string) (any, int) {
	var grant passkeySetup
	supplied := sha256.Sum256([]byte(code))
	if privatefs.ReadJSON(a.setupPath, &grant) != nil || time.Now().After(grant.Expires) ||
		subtle.ConstantTimeCompare(supplied[:], grant.Hash[:]) != 1 {
		return object{"code": "invalid_setup_code"}, 403
	}
	options, session, err := a.keys.BeginRegistration(a.owner,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired}))
	if err != nil || os.Remove(a.setupPath) != nil {
		return object{"code": "unavailable"}, 503
	}
	a.registration, a.registrationID = session, identity.ID()
	a.registrationApproval, a.registrationExpiry = req.ID, grant.Expires
	return object{"registration_id": a.registrationID, "publicKey": options.Response}, 200
}

func (a *routerApprovals) finishSetup(req *routerCommandApproval, action routerApprovalAction) (any, int) {
	if a.registration == nil || a.registrationID != action.Registration ||
		a.registrationApproval != req.ID || time.Now().After(a.registrationExpiry) {
		return object{"code": "expired"}, 410
	}
	registration := *a.registration
	a.registration, a.registrationID = nil, ""
	parsed, err := protocol.ParseCredentialCreationResponseBody(bytes.NewReader(action.Credential))
	if err != nil {
		return object{"code": "invalid_passkey"}, 403
	}
	credential, err := a.keys.CreateCredential(a.owner, registration, parsed)
	if err != nil {
		return object{"code": "invalid_passkey"}, 403
	}
	if err := a.saveCredential(credential); err != nil {
		return object{"code": "unavailable"}, 503
	}
	for _, pending := range a.pending {
		pending.challenge, pending.options = nil, nil
	}
	return object{"state": "registered"}, 200
}

func (a *routerApprovals) saveCredential(credential *webauthn.Credential) error {
	if err := privatefs.WriteJSON(a.credentialPath, credential); err != nil {
		return err
	}
	a.owner.credential = []webauthn.Credential{*credential}
	return nil
}
