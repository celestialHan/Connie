package identity

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"connie/internal/pkg/privatefs"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Enrollment is only available to a separate, explicitly started CLI process.
// The Daemon has no operation for changing this trust anchor.
type approver struct {
	Handle     []byte
	Credential webauthn.Credential
}

func (u approver) WebAuthnID() []byte          { return u.Handle }
func (u approver) WebAuthnName() string        { return "Connie " + string(u.Handle[:8]) }
func (u approver) WebAuthnDisplayName() string { return u.WebAuthnName() }
func (u approver) WebAuthnCredentials() []webauthn.Credential {
	if len(u.Credential.ID) == 0 {
		return nil
	}
	return []webauthn.Credential{u.Credential}
}

func passkeyPath(home string) string { return filepath.Join(home, "config", "approval-passkey.json") }

func relyingParty(origin string) (*webauthn.WebAuthn, error) {
	return webauthn.New(&webauthn.Config{
		RPID: "localhost", RPDisplayName: "Connie", RPOrigins: []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			UserVerification: protocol.VerificationRequired, ResidentKey: protocol.ResidentKeyRequirementPreferred,
		},
	})
}

// The operation is constructed by the trusted caller, never deserialized from a browser.
type Operation struct {
	Space, Action, ID, Request, Binding string
}

type Proof struct {
	Session    string          `json:"session,omitempty"`
	Challenge  string          `json:"challenge"`
	Credential json.RawMessage `json:"credential"`
}

type ceremony struct {
	operation Operation
	session   webauthn.SessionData
	until     time.Time
}

type ApprovalKeys struct {
	Login   *GoogleLogin
	mu      sync.Mutex
	path    string
	rp      *webauthn.WebAuthn
	owner   approver
	pending map[string]ceremony
}

var ErrNotEnrolled = errors.New("approval passkey unavailable")
var ErrInvalidProof = errors.New("approval verification failed")

func NewApprovalKeys(home, origin string) *ApprovalKeys {
	k := &ApprovalKeys{path: passkeyPath(home), pending: make(map[string]ceremony)}
	addr, err := url.Parse(origin)
	if err == nil && addr.Scheme == "http" && addr.Port() != "" && (addr.Hostname() == "127.0.0.1" || addr.Hostname() == "localhost" || addr.Hostname() == "::1") {
		auth, err := relyingParty("http://localhost:" + addr.Port())
		if err == nil {
			k.rp = auth
		}
	}
	return k
}

// Verify returns options on the first call. Only (nil, nil) authorizes the operation.
// Each random challenge identifies one immutable operation in this Daemon generation.
func (k *ApprovalKeys) Verify(op Operation, proof *Proof) (*protocol.CredentialAssertion, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Login != nil {
		if proof == nil || !k.Login.Active(proof.Session) {
			return nil, ErrInvalidProof
		}
		return nil, nil
	}
	if k.rp == nil {
		return nil, ErrNotEnrolled
	}
	if k.owner.Handle == nil {
		var owner approver
		if privatefs.ReadJSON(k.path, &owner) != nil || len(owner.Handle) != 32 || len(owner.Credential.PublicKey) == 0 ||
			len(owner.Credential.ID) == 0 || !owner.Credential.Flags.UserVerified {
			return nil, ErrNotEnrolled
		}
		k.owner = owner
	}
	now := time.Now()
	for key, p := range k.pending {
		if !now.Before(p.until) {
			delete(k.pending, key)
		}
	}
	if proof == nil {
		if len(k.pending) >= 128 {
			return nil, ErrInvalidProof
		}
		options, session, err := k.rp.BeginLogin(k.owner, webauthn.WithUserVerification(protocol.VerificationRequired))
		if err != nil {
			return nil, ErrInvalidProof
		}
		options.Response.Timeout = 60000
		k.pending[session.Challenge] = ceremony{op, *session, now.Add(time.Minute)}
		return options, nil
	}
	pending, found := k.pending[proof.Challenge]
	delete(k.pending, proof.Challenge)
	if !found || pending.operation != op {
		return nil, ErrInvalidProof
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(proof.Credential)
	if err != nil {
		return nil, ErrInvalidProof
	}
	cred, err := k.rp.ValidateLogin(k.owner, pending.session, parsed)
	if err != nil || !parsed.Response.AuthenticatorData.Flags.UserVerified() || cred.Authenticator.CloneWarning || !time.Now().Before(pending.until) {
		return nil, ErrInvalidProof
	}
	k.owner.Credential = *cred
	return nil, nil
}

func saveApprover(home string, user approver) error {
	path := passkeyPath(home)
	if err := privatefs.CheckDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	// Do not let a second or concurrent enrollment replace an existing key.
	f, err := privatefs.Open(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, false)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = json.NewEncoder(f).Encode(user); err != nil {
		return err
	}
	return f.Sync()
}
