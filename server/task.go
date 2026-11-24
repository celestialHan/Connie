package server

import (
	"database/sql"
	"errors"
)

func (s *Server) ingress(tx *sql.Tx, e Envelope, didExpire *bool, link *logLink) (taskView, error) {
	p := e.Payload
	if e.Type == "dispatch" && dispatchHash(p) != str(p, "content_hash") {
		return taskView{}, invalidHash
	}
	id := str(p, "task_id")
	t, err := loadMockTask(tx, id)
	if errors.Is(err, notFound) && e.Type == "dispatch" {
		return s.createTask(tx, e)
	}
	if err != nil {
		return taskView{}, err
	}

	if e.Type == "dispatch" {
		resolved, ok := s.config.sources[str(obj(p, "source"), "message_ref")]
		if !ok || resolved.MessageRef != t.Source.MessageRef ||
			resolved.Initiator != str(p, "initiator") || resolved.AuthorizationRef != str(p, "authorization_ref") {
			return taskView{}, forbidden
		}
	}
	if str(p, "content_hash") != t.Source.ContentHash {
		return taskView{}, hashConflict
	}
	if !same(obj(p, "target"), t.target()) {
		return taskView{}, forbidden
	}
	active, ok := s.config.sources[t.Source.MessageRef]
	if !ok || !same(active, t.Source) || !s.config.registered(str(t.target(), "executor_id"), str(t.target(), "agent_id")) {
		return taskView{}, forbidden
	}
	if e.Type != "cancel_request" && !active.matches(p) {
		return taskView{}, forbidden
	}
	if e.Type == "cancel_request" && !active.AllowCancel {
		return taskView{}, forbidden
	}
	link.fillTask(t)
	now := s.now().UnixMilli()
	*didExpire = t.expire(now)
	if *didExpire {
		if err := saveMockTask(tx, t); err != nil {
			return taskView{}, err
		}
	}
	replay, err := t.replay(e)
	if err != nil {
		return taskView{}, err
	}
	if replay {
		return t.View, nil
	}
	switch e.Type {
	case "confirmation":
		gate := t.View.Confirmation
		if gate.ExpiresAt == nil {
			return taskView{}, conflict
		}
		if num(p, "expires_at") != *gate.ExpiresAt || str(p, "binding_hash") != *gate.BindingHash {
			return taskView{}, conflict
		}
		decision := str(p, "decision")
		if gate.State == "expired" {
			return taskView{}, expired
		}
		if gate.State != "pending" {
			if gate.State != decision {
				return taskView{}, conflict
			}
		} else {
			if t.View.CancelRequested {
				return taskView{}, conflict
			}
			t.View.Confirmation.State = decision
			t.Eligible = decision == "approve"
		}
	case "cancel_request":
		if t.Cancel == nil {
			t.Cancel = &e
			t.View.CancelRequested = true
		}
		// A pending gate stays visible as pending until expiry. The cancel
		// latch permanently prevents consuming the gate.
	}
	t.record(e)
	if err := saveMockTask(tx, t); err != nil {
		return taskView{}, err
	}
	return t.View, nil
}

func (s *Server) createTask(tx *sql.Tx, e Envelope) (taskView, error) {
	p := e.Payload
	target := obj(p, "target")
	id := str(p, "task_id")
	src, ok := s.config.sources[str(obj(p, "source"), "message_ref")]
	if !ok || !src.matches(p) {
		return taskView{}, forbidden
	}

	// Global uniqueness applies across partitions. Only check for a collision;
	// no opposing partition state or task ID enters the fixture flow.
	var collision bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM task WHERE id=? OR source_ref=?)",
		[]byte(id), []byte(src.MessageRef)).Scan(&collision); err != nil {
		return taskView{}, err
	}
	if collision {
		return taskView{}, conflict
	}

	// The contract preserves array order and repeated references in the hash;
	// the byte budget counts only distinct seed copies.
	inputs := map[string]seed{}
	total := 0
	for _, v := range list(p, "input_artifacts") {
		input := v.(Object)
		key := str(input, "artifact_id")
		item, ok := s.config.seeds[key]
		if !ok {
			return taskView{}, notReady
		}
		if item.Hash != str(input, "hash") {
			return taskView{}, invalidHash
		}
		if _, seen := inputs[key]; !seen {
			total += len(item.Bytes)
			if total > maxTaskBytes {
				return taskView{}, classifiedFailure{tooLarge, "artifact_quota_exceeded"}
			}
			inputs[key] = item
		}
	}
	// Isolate an injected router from the trusted decoded snapshot.
	routedInput, err := decodeEnvelope(jsonBytes(e))
	if err != nil {
		return taskView{}, err
	}
	srcInput := src
	srcInput.Target = append([]any(nil), src.Target...)
	routed, err := s.router.Route(routedInput, srcInput)
	if err != nil {
		return taskView{}, err
	}
	if !same(routed, e) {
		return taskView{}, forbidden
	}

	t := task{
		View:   taskView{Dispatch: e, Confirmation: confirmationView{State: "none"}, Reply: replyView{State: "none", ReplyRef: src.ReplyRef}},
		Source: src, Eligible: !src.ConfirmationRequired, Dedup: map[string]map[string]Envelope{},
	}
	t.record(e)
	if _, err := tx.Exec("INSERT INTO task(id,source_ref,executor_id,agent_id,state,source_kind) VALUES(?,?,?,?,?,'fixture')",
		[]byte(id), []byte(src.MessageRef), []byte(str(target, "executor_id")), []byte(str(target, "agent_id")), jsonBytes(t)); err != nil {
		return taskView{}, err
	}
	for key, input := range inputs {
		if err := s.publishSeed(tx, id, key, input); err != nil {
			return taskView{}, err
		}
	}
	if src.ConfirmationRequired {
		exp := s.now().Add(s.config.ttl).UnixMilli()
		binding := confirmationHash(p, exp)
		t.View.Confirmation = confirmationView{"pending", &exp, &binding}
		if err := saveMockTask(tx, &t); err != nil {
			return taskView{}, err
		}
	}
	return t.View, nil
}

func terminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}

func (s *Server) poll(tx *sql.Tx, executor, agent string) ([]Envelope, error) {
	rows, err := tx.Query("SELECT state FROM task WHERE executor_id=? AND agent_id=? AND "+mockTaskSource+" ORDER BY id", []byte(executor), []byte(agent))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Envelope{}
	size := len(`{"messages":[]}`)
	add := func(e Envelope) bool {
		n := len(jsonBytes(e))
		if len(out) > 0 {
			n++
			if size+n > maxEnvelope {
				return false
			}
		}
		size += n
		out = append(out, e)
		return true
	}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var t task
		if err := t.unmarshal(raw); err != nil {
			return nil, err
		}
		if !t.Eligible {
			continue
		}
		if t.View.LastEventSeq == 0 && !add(t.View.Dispatch) {
			break
		}
		if t.Cancel != nil && !terminal(t.state()) && !add(*t.Cancel) {
			break
		}
	}
	return out, rows.Err()
}
