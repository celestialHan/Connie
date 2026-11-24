package server

import "database/sql"

func (s *Server) event(tx *sql.Tx, t *task, e Envelope) error {
	p := e.Payload
	if str(p, "content_hash") != t.Source.ContentHash {
		return hashConflict
	}
	if !t.Eligible {
		return notReady
	}
	replay, err := t.replay(e)
	if err != nil {
		return err
	}
	if e.Type == "sync" {
		if err := t.checkSync(p); err != nil {
			return err
		}
		if replay {
			return nil
		}
		t.record(e)
		return saveMockTask(tx, t)
	}
	if replay {
		return nil
	}
	seq := num(p, "event_seq")
	if seq != t.View.LastEventSeq+1 {
		return conflict
	}
	if err := t.transition(e); err != nil {
		return err
	}
	if e.Type == "result" {
		checked := make(map[string]bool)
		for _, v := range list(p, "artifact_ids") {
			id := v.(string)
			if checked[id] {
				continue
			}
			checked[id] = true
			a, err := loadArtifact(tx, str(p, "task_id"), id)
			if err != nil {
				return err
			}
			if a == nil || a.Key == "" {
				return notReady
			}
			f, err := s.openVerified(a)
			if err != nil {
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
		if s.sender == nil {
			return unavailable
		}
		toSend, err := decodeEnvelope(jsonBytes(e))
		if err != nil {
			return err
		}
		src := t.Source
		src.Target = append([]any(nil), src.Target...)
		outcome := s.sender.Outcome(src, toSend)
		if outcome != "sent" && outcome != "unknown" {
			return unavailable
		}
		ref := str(p, "idempotency_key")
		t.View.Result = &e
		t.View.Reply.State = outcome
		t.View.Reply.ResultRef = &ref
	}
	t.View.LastEventSeq = seq
	t.Events = append(t.Events, e)
	t.record(e)
	return saveMockTask(tx, t)
}

func (t *task) mappingMatches(thread, turn string) bool {
	expected := t.Thread
	if expected == "" {
		expected = str(t.target(), "threadId")
	}
	return (thread == "" || expected == "" || thread == expected) && (turn == "" || t.Turn == "" || turn == t.Turn)
}

func (t *task) transition(e Envelope) error {
	p := e.Payload
	prior, next := t.state(), str(p, "execution_state")
	thread, turn, evidence := str(p, "threadId"), str(p, "turnId"), str(p, "evidence")
	if !t.mappingMatches(thread, turn) || t.View.Result != nil {
		return conflict
	}
	switch {
	case prior == "":
		if next != "accepted" {
			return conflict
		}
	case terminal(prior):
		if e.Type != "result" || prior != next || evidence != t.Evidence || turn != t.Turn {
			return conflict
		}
		last := t.Events[len(t.Events)-1].Payload
		if thread != str(last, "threadId") {
			return conflict
		}
	default:
		if next == "accepted" {
			return conflict
		}
	}
	switch evidence {
	case "start_revoked":
		if !t.View.CancelRequested || t.Turn != "" || (prior != "accepted" && !terminal(prior)) {
			return conflict
		}
	case "interrupted":
		if !t.View.CancelRequested {
			return conflict
		}
	}
	if thread != "" {
		t.Thread = thread
	}
	if turn != "" {
		t.Turn = turn
	}
	t.Evidence = evidence
	t.View.ExecutionState = &next
	return nil
}

func (t *task) checkSync(p Object) error {
	seq, ack := num(p, "event_seq"), num(p, "last_event_seq")
	waterline := t.View.LastEventSeq
	if ack > seq || ack > waterline {
		return conflict
	}
	thread, turn, ref := str(p, "threadId"), str(p, "turnId"), str(p, "result_ref")
	state := str(p, "execution_state")
	if !t.mappingMatches(thread, turn) {
		return conflict
	}
	if seq <= waterline {
		known := t.Events[seq-1].Payload
		if state != str(known, "execution_state") ||
			(thread != "" && thread != str(known, "threadId")) ||
			(turn != "" && turn != str(known, "turnId")) {
			return conflict
		}
	}
	if ref != "" {
		if t.View.Result == nil {
			if seq <= waterline {
				return conflict
			}
		} else {
			known := t.View.Result.Payload
			if ref != str(known, "idempotency_key") || state != str(known, "execution_state") ||
				thread != str(known, "threadId") || turn != str(known, "turnId") || seq != num(known, "event_seq") {
				return conflict
			}
		}
	}
	return nil
}
