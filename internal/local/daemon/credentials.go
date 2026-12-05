package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/identity"
	"connie/internal/local/localstore"
)

type credential struct {
	Token   string `json:"token"`
	Expires int64  `json:"expires_at"`
	Epoch   string `json:"server_epoch,omitempty"`
}

func (d *Daemon) role(ctx context.Context, fields object) (string, error) {
	c, err := d.roleCredential(ctx, fields, false)
	return c.Token, err
}

func (d *Daemon) roleCredential(ctx context.Context, fields object, refresh bool) (credential, error) {
	d.credentialsMu.Lock()
	defer d.credentialsMu.Unlock()
	key, _ := json.Marshal(fields)
	existing := d.credentials[string(key)]
	if !refresh && existing.Expires > time.Now().Add(time.Minute).UnixMilli() {
		return existing, nil
	}
	delete(d.credentials, string(key))
	// A forced renewal can reach the current server before the work scan sees its epoch.
	var c credential
	if err := d.post(ctx, collabclient.Route("tokens"), identity.ID(), maps.Clone(fields), &c); err != nil {
		return credential{}, err
	}
	if c.Token == "" || c.Token == d.Token || c.Expires <= time.Now().UnixMilli() ||
		fields["attach_mode"] == "cooperative" && c.Epoch == "" {
		return credential{}, errors.New("invalid role credential")
	}
	if d.credentials == nil {
		d.credentials = make(map[string]credential)
	}
	d.credentials[string(key)] = c
	return c, nil
}

func (d *Daemon) refreshPending(ctx context.Context) error {
	for _, table := range []localstore.Table{localstore.Router, localstore.Queue} {
		records, err := d.Store.Rows(table)
		if err != nil {
			return err
		}
		for _, record := range records {
			var r row
			if err := json.Unmarshal(record.JSON, &r); err != nil {
				return err
			}
			r.Spec.Space = r.Space
			if r.State != "running" {
				continue
			}
			proof, observeErr := d.Host.Reconcile(ctx, r.Spec)
			if observeErr != nil || !proof.Verified || proof.State != "running" {
				continue
			}
			fields := object{"role": "router", "space_id": r.Space, "claim_id": r.Claim}
			if table == localstore.Queue {
				fields["role"], fields["task_id"], fields["session_id"], fields["cwd"] = "worker", r.Task, r.Session, r.CWD
				h, ok := d.Host.(interface {
					ProofHash(spec host.Spec) (string, error)
				})
				if !ok {
					continue
				}
				hash, err := h.ProofHash(r.Spec)
				if err != nil {
					continue
				}
				fields["attach_proof_hash"] = hash
			}
			token, err := d.role(ctx, fields)
			if err != nil {
				continue
			}
			if err = d.Host.Refresh(ctx, r.Spec, token); err != nil {
				continue
			}
			if !r.CredentialPending {
				continue
			}
			r.CredentialPending = false
			if err = d.persist(table, r); err != nil {
				return err
			}
		}
	}
	return nil
}
