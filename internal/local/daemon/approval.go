package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"connie/internal/local/agentadapter"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"github.com/go-webauthn/webauthn/protocol"
)

// All local UI and control-socket callers share this check. An IPC bearer alone
// cannot grant authority. The Router's separate review can only reject or forward.
func approvalControl(runtime *host.Runtime, keys *identity.ApprovalKeys, space string, raw json.RawMessage) (any, int) {
	var payload struct {
		Approval struct {
			Action  string          `json:"action"`
			ID      string          `json:"id"`
			Request string          `json:"request_id"`
			Binding string          `json:"binding_hash"`
			Proof   *identity.Proof `json:"proof"`
		}
	}
	if json.Unmarshal(raw, &payload) != nil {
		return object{"code": "invalid_request"}, 400
	}
	a := payload.Approval
	op := identity.Operation{Space: space, Action: a.Action, ID: a.ID, Request: a.Request, Binding: a.Binding}
	var options *protocol.CredentialAssertion
	var state string
	var err error
	switch a.Action {
	case "status":
		return runtime.RouterApprovalStatus(space), 200
	case "approve", "approve_session", "reject", "revoke_session":
		state, options, err = runtime.DecideCommand(keys, op, a.Proof)
	case "spawn", "spawn_remember", "enable_spawn":
		if op.ID == "" || op.Request == "" || keys == nil {
			return object{"code": "invalid_request"}, 400
		}
		options, err = keys.Verify(op, a.Proof)
		state = "verified"
	default:
		return object{"code": "invalid_request"}, 400
	}
	switch {
	case errors.Is(err, host.ErrBinding):
		return object{"code": "expired"}, 410
	case errors.Is(err, identity.ErrNotEnrolled):
		return object{"code": "passkey_setup_required"}, 403
	case err != nil:
		return object{"code": "passkey_invalid"}, 403
	case options != nil:
		return object{"code": "passkey_required", "options": options.Response}, 200
	default:
		return object{"state": state}, 200
	}
}

func loginControl(ctx context.Context, login *identity.GoogleLogin, runtime *host.Runtime, d *Daemon, raw json.RawMessage) (any, int) {
	var cmd struct {
		Action, Session, Nonce, Credential string
		Space                              string `json:"space_id"`
		Settings                           json.RawMessage
		Revision                           string
	}
	if login == nil || json.Unmarshal(raw, &cmd) != nil {
		return object{"code": "login_unavailable"}, 503
	}
	switch cmd.Action {
	case "codex_settings", "codex_save", "codex_scan", "codex_history":
		if !login.Active(cmd.Session) {
			return object{"code": "login_required"}, 401
		}
		if cmd.Action == "codex_history" {
			user, err := os.UserHomeDir()
			if err != nil {
				return object{"code": "unavailable"}, 503
			}
			history := map[string]string{}
			for _, item := range agentadapter.Discover(ctx, user, os.Getenv("CODEX_HOME"), os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("TRAECLI_HOME")) {
				if item.Tool == "codex" {
					history[item.ID] = item.Title
				}
			}
			return object{"history": history}, 200
		}
		if cmd.Action == "codex_save" || cmd.Action == "codex_scan" {
			var raw []byte
			if cmd.Action == "codex_save" {
				if len(cmd.Settings) == 0 {
					return object{"code": "invalid_request"}, 400
				}
				raw = cmd.Settings
			}
			if err := runtime.UpdateProfiles(raw, cmd.Revision, d.capabilitiesChanged); err != nil {
				if errors.Is(err, host.ErrStalePolicy) {
					return object{"code": "profile_stale"}, 409
				}
				return object{"code": "profile_conflict"}, 409
			}
			return object{"busy": true}, 200
		}
		settings, err := runtime.CodexSettings(cmd.Space)
		if err != nil {
			return object{"code": "unavailable"}, 503
		}
		return settings, 200
	case "status", "codex_login":
		if !login.Active(cmd.Session) {
			return object{"authenticated": false}, 200
		}
		if cmd.Action == "codex_login" {
			runtime.LoginMissing(d.capabilitiesChanged)
		}
		role, busy := runtime.LoginStatus()
		return object{"authenticated": true, "codex_login": role, "signing_in": busy}, 200
	case "begin":
		nonce := login.Begin()
		if nonce == "" {
			return object{"code": "busy"}, 429
		}
		return object{"client_id": login.ClientID, "nonce": nonce}, 200
	case "finish":
		session := login.Finish(ctx, cmd.Nonce, cmd.Credential)
		if session == "" {
			return object{"code": "login_denied"}, 403
		}
		return object{"session": session}, 200
	case "renew":
		active, err := login.Renew(cmd.Session)
		if err != nil {
			return object{"code": "login_unavailable"}, 503
		}
		return object{"authenticated": active}, 200
	case "logout":
		if login.Logout(cmd.Session) != nil {
			return object{"code": "login_unavailable"}, 503
		}
		return object{"authenticated": false}, 200
	default:
		return object{"code": "invalid_request"}, 400
	}
}

func (d *Daemon) capabilitiesChanged() { d.mu.Lock(); defer d.mu.Unlock(); d.ready.Store(false) }
