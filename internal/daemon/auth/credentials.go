package auth

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/identity"
	"connie/internal/serverapi"
)

type Credential struct {
	Token   string `json:"token"`
	Expires int64  `json:"expires_at"`
	Epoch   string `json:"server_epoch,omitempty"`
}

func (d *Client) Role(ctx context.Context, fields object) (string, error) {
	c, err := d.RoleCredential(ctx, fields, false)
	return c.Token, err
}

type renewal struct {
	done  chan struct{}
	grant Credential
	err   error
}

func (c Credential) RefreshAt() time.Time {
	return time.UnixMilli(c.Expires).Add(-time.Minute)
}

func (d *Client) RoleCredential(ctx context.Context, fields object, refresh bool) (Credential, error) {
	raw, err := json.Marshal(fields)
	if err != nil {
		return Credential{}, err
	}
	key := string(raw)
	d.credentialsMu.Lock()
	if existing, ok := d.credentials[key]; ok && !refresh && time.Now().Before(existing.RefreshAt()) {
		d.credentialsMu.Unlock()
		return existing, nil
	}
	if pending := d.renewing[key]; pending != nil {
		d.credentialsMu.Unlock()
		select {
		case <-ctx.Done():
			return Credential{}, ctx.Err()
		case <-pending.done:
			return pending.grant, pending.err
		}
	}
	delete(d.credentials, key)
	if d.renewing == nil {
		d.renewing = make(map[string]*renewal)
	}
	pending := &renewal{done: make(chan struct{})}
	d.renewing[key] = pending
	d.credentialsMu.Unlock()

	grant, err := d.issueCredential(ctx, fields)
	d.credentialsMu.Lock()
	defer d.credentialsMu.Unlock()
	// A scan can invalidate this generation while the HTTP request is in flight.
	if d.renewing[key] != pending {
		grant, err = Credential{}, errors.New("role credential invalidated during renewal")
	} else {
		delete(d.renewing, key)
		if err == nil {
			if d.credentials == nil {
				d.credentials = make(map[string]Credential)
			}
			d.credentials[key] = grant
		}
	}
	pending.grant, pending.err = grant, err
	close(pending.done)
	return grant, err
}

func (d *Client) issueCredential(ctx context.Context, fields object) (Credential, error) {
	var c Credential
	if err := d.Post(ctx, serverapi.Route("tokens"), identity.ID(), maps.Clone(fields), &c); err != nil {
		return Credential{}, err
	}
	if c.Token == "" || c.Token == d.Token || c.Expires <= time.Now().UnixMilli() ||
		fields["attach_mode"] == "cooperative" && c.Epoch == "" {
		return Credential{}, errors.New("invalid role credential")
	}
	return c, nil
}

// WithCredential retries once on a rejected credential. Permission denials
// without a stale-credential signal must not cause a second request.
func WithCredential[T any](issue func(refresh bool) (string, error), send func(token string) (T, error)) (T, error) {
	token, err := issue(false)
	if err != nil {
		var zero T
		return zero, err
	}
	result, err := send(token)
	if !serverapi.IsAuthRejection(err) {
		return result, err
	}
	token, err = issue(true)
	if err != nil {
		var zero T
		return zero, err
	}
	return send(token)
}

func WithRouterCredential[T any](ctx context.Context, client *Client, space, claim string, send func(token string) (T, error)) (T, error) {
	return WithCredential(func(refresh bool) (string, error) {
		grant, err := client.routerCredential(ctx, space, claim, refresh)
		return grant.Token, err
	}, send)
}

func (d *Client) RouterCredential(ctx context.Context, space, claim string) (Credential, error) {
	return d.routerCredential(ctx, space, claim, false)
}

func (d *Client) routerCredential(ctx context.Context, space, claim string, refresh bool) (Credential, error) {
	return d.RoleCredential(ctx, object{"role": "router", "space_id": space, "claim_id": claim}, refresh)
}

// A recovery grant must never satisfy an ordinary Router credential lookup.
func (d *Client) RouterRecoveryToken(ctx context.Context, space, claim string) (string, error) {
	return d.Role(ctx, object{"role": "router", "space_id": space, "claim_id": claim, "router_recovery": true})
}

// WorkerCredential requires proof of the running task from the local host.
func (d *Client) WorkerCredential(ctx context.Context, h CredentialHost, r model.Execution) (Credential, error) {
	host, ok := h.(taskProof)
	if !ok {
		return Credential{}, runtime.ErrUnavailable
	}
	hash, err := host.ProofHash(r.Spec)
	if err != nil {
		return Credential{}, err
	}
	return d.TaskCredential(ctx, r, hash)
}

func (d *Client) TaskCredential(ctx context.Context, r model.Execution, proofHash string) (Credential, error) {
	return d.RoleCredential(ctx, object{"role": "worker", "space_id": r.Space, "session_id": r.Session, "cwd": r.CWD,
		"task_id": r.Task, "claim_id": r.Claim, "attach_proof_hash": proofHash}, false)
}
