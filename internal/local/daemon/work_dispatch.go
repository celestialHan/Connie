package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"connie/internal/local/collabclient"
	"connie/internal/local/host"
	"connie/internal/local/localstore"
)

func (d *Daemon) process(ctx context.Context) error {
	rows, err := d.Store.Rows(localstore.Inbox)
	if err != nil {
		return err
	}
	for _, record := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var w work
		if err := json.Unmarshal(record.JSON, &w); err != nil {
			return err
		}
		if w.Daemon != d.ID || w.ID != record.ID {
			continue
		}
		if w.Delivery == "dispatching" {
			if err = d.receipt(w, "unknown", object{"delivery_reason": "host_unconfirmed"}); err != nil {
				return err
			}
			continue
		}
		if w.Delivery != "" && w.Delivery != "queued" {
			continue
		}
		switch {
		case w.Kind == "spawn":
			err = d.spawn(ctx, w)
		case w.Kind == "task":
			err = d.dispatch(ctx, w)
		case w.Kind == "cancel":
			err = d.cancelTask(ctx, w)
			if err == nil && w.TargetRole == "worker" {
				err = d.deliver(ctx, w, record)
			}
		case w.Kind == "wake" && !w.Notification:
			if err = d.wake(ctx, w); err != nil {
				var fault *collabclient.HTTPError
				if errors.As(err, &fault) {
					continue
				}
				return err
			}
		case w.Notification || slices.Contains([]string{"steer", "message", "reply", "result_available", "question", "worker_joined", "worker_message_notice", "worker_ready"}, w.Kind):
			err = d.deliver(ctx, w, record)
		}
		if err != nil {
			var fault *collabclient.HTTPError
			if errors.As(err, &fault) || errors.Is(err, host.ErrBusy) || errors.Is(err, host.ErrUnavailable) {
				continue
			}
			return err
		}
	}
	return nil
}

func (d *Daemon) wake(ctx context.Context, w work) error {
	if !d.Host.Probe().Resume {
		return nil
	}
	routers, err := d.Store.Rows(localstore.Router)
	if err != nil {
		return err
	}
	active := 0
	for _, record := range routers {
		var current row
		if err := json.Unmarshal(record.JSON, &current); err != nil {
			return err
		}
		if current.State != "completed" {
			active++
		}
	}
	if active >= 3 {
		return nil
	}
	existing, found, err := d.get(localstore.Router, w.Space)
	if err != nil {
		return err
	}
	if found && (existing.Work == w.ID || existing.State != "completed") {
		return nil
	}
	var claim work
	if err = d.post(ctx, collabclient.Route("claims"), "wake:"+w.ID, object{"daemon_id": d.ID, "work_id": w.ID}, &claim); err != nil {
		return err
	}
	if claim.Claim == "" || claim.Kind != "wake" || claim.Daemon != d.ID || claim.Space != w.Space || claim.ID != w.ID ||
		claim.State != "claimed" || claim.Session != w.Session {
		return errors.New("unconfirmed Router claim")
	}
	r := row{ID: w.Space, Space: w.Space, State: "starting", ControllerGrant: digest([]byte(d.Token)), Spec: host.Spec{Claim: claim.Claim, Session: claim.Session, Work: w.ID, Space: w.Space, Scope: claim.Scope}}
	if err = d.persist(localstore.Router, r); err != nil {
		return err
	}
	token, err := d.role(ctx, object{"role": "router", "space_id": w.Space, "claim_id": r.Claim})
	if err != nil {
		return err
	}
	spec := r.Spec
	spec.Credential = token
	proof, startErr := d.Host.StartRouter(ctx, spec)
	if startErr != nil || !proof.Verified || !proof.Owned || proof.Claim != r.Claim || proof.Session == "" ||
		r.Session != "" && r.Session != proof.Session {
		r.State = "unknown"
		return d.stage(localstore.Router, r, "unknown", object{})
	}
	r.State, r.Session = "running", proof.Session
	r.NativeThread = proof.Thread
	r.CredentialPending = d.Host.Refresh(ctx, r.Spec, token) != nil
	if err := d.stage(localstore.Router, r, "started", object{"session_id": r.Session}); err != nil {
		return err
	}
	if d.Mode != "mock" && d.Host.Probe().Backend != "exec" {
		if err := d.flush(ctx); err != nil {
			return err
		}
		spec := r.Spec
		spec.Work = "start:" + w.ID
		_, _ = d.Host.Input(ctx, spec, "Read the Connie project name and coordinate the requested work using the Connie tools.")
	}
	return nil
}

func (d *Daemon) messageImages(ctx context.Context, w work) ([]host.Image, error) {
	if len(w.Images) > 4 {
		return nil, errors.New("too many message images")
	}
	images := make([]host.Image, 0, len(w.Images))
	total := 0
	for _, image := range w.Images {
		total += image.Size
		if image.Size <= 0 || image.Size > detailLimit || total > 8<<20 {
			return nil, errors.New("invalid message image size")
		}
		path := collabclient.Route("spaces", w.Space, "messages", w.ID, "images", image.ID)
		payload, err := d.HTTP.GetBytes(ctx, path, d.Token, image.Size)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(payload)
		if len(payload) != image.Size || hex.EncodeToString(sum[:]) != image.Hash || http.DetectContentType(payload) != image.MediaType {
			return nil, errors.New("message image failed verification")
		}
		images = append(images, host.Image{MediaType: image.MediaType, Bytes: payload})
	}
	return images, nil
}

func (d *Daemon) receipt(w work, state string, details object) error {
	id := "delivery:" + w.ID + ":" + state
	details["work_id"], details["delivery_state"] = w.ID, state
	w.Delivery = state
	return d.Store.Transaction(func(t *localstore.Tx) error {
		if err := t.Save(localstore.Inbox, w.ID, w); err != nil {
			return err
		}
		return t.Save(localstore.Outbox, id, object{"work_id": w.ID, "payload": details})
	})
}
