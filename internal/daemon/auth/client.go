package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"connie/internal/daemon/model"
	"connie/internal/serverapi"
)

type object = map[string]any

const DetailLimit = 4 * 1024 * 1024

// Client shares role credentials across background services and local commands.
type Client struct {
	HTTP          *serverapi.HTTP
	ID, Token     string
	credentialsMu sync.Mutex
	credentials   map[string]Credential
	renewing      map[string]*renewal
	renewals      RenewalService
}

func (d *Client) InvalidateCredentials() {
	d.credentialsMu.Lock()
	defer d.credentialsMu.Unlock()
	d.credentials = nil
	d.renewing = nil
	if d.renewals != nil {
		d.renewals.resetRenewals()
	}
}

func (d *Client) Request(ctx context.Context, method, path string, body any, limit int, out any) error {
	raw, err := d.HTTP.Request(ctx, method, path, d.Token, body, limit)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (d *Client) Post(ctx context.Context, path, id string, body object, out any) error {
	body["request_id"] = id
	return d.Request(ctx, http.MethodPost, path, body, DetailLimit, out)
}

func (d *Client) Path() string { return serverapi.Route("daemons", d.ID) }

func Digest(value []byte) string { sum := sha256.Sum256(value); return hex.EncodeToString(sum[:]) }

func (d *Client) AsRole(ctx context.Context, token, method, path, id string, body object, out any) error {
	if body != nil {
		body["request_id"] = id
	}
	response, err := d.HTTP.Request(ctx, method, path, token, body, DetailLimit)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(response, out)
}

func (d *Client) ClaimEvent(ctx context.Context, w model.Event, id string, body object) (model.Event, error) {
	body["daemon_id"], body["work_id"] = d.ID, w.ID
	var claim model.Event
	err := d.Post(ctx, serverapi.Route("claims"), id, body, &claim)
	if err == nil && (claim.Claim == "" || claim.Kind != w.Kind || claim.Daemon != d.ID ||
		claim.Space != w.Space || claim.ID != w.ID) {
		err = errors.New("unconfirmed work claim")
	}
	return claim, err
}
