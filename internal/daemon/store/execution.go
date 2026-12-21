package store

import (
	"errors"
	"strconv"

	"connie/internal/daemon/model"
)

func (s *Store) GetWorker(id string) (w model.Worker, found bool, err error) {
	err = s.Transaction(func(t *Tx) error { var e error; found, e = t.Get(Worker, id, &w); return e })
	return
}

func (s *Store) SaveExecution(table Table, r model.Execution) error {
	return s.Transaction(func(t *Tx) error {
		if table == Router && r.State != "completed" {
			var current model.Execution
			_, err := t.Get(table, r.ID, &current)
			if err != nil || current.Claim == r.Claim && current.State == "completed" {
				return err
			}
		}
		return t.Save(table, r.ID, r)
	})
}

func (s *Store) GetExecution(table Table, id string) (r model.Execution, found bool, err error) {
	err = s.Transaction(func(t *Tx) error { var e error; found, e = t.Get(table, id, &r); return e })
	return
}

// StageEvent commits the state change and its ordered receipt together.
func (s *Store) StageEvent(table Table, r model.Execution, kind string, evidence map[string]any) error {
	return s.stageEvent(table, &r, kind, evidence, false)
}

// StageStart marks the handoff that can continue only after this event is confirmed.
func (s *Store) StageStart(table Table, r *model.Execution, evidence map[string]any) error {
	next := *r
	if err := s.stageEvent(table, &next, "started", evidence, true); err != nil {
		return err
	}
	*r = next
	return nil
}

func (s *Store) stageEvent(table Table, r *model.Execution, kind string, evidence map[string]any, pendingStart bool) error {
	return s.Transaction(func(t *Tx) error {
		var current model.Execution
		exists, err := t.Get(table, r.ID, &current)
		if err != nil {
			return err
		}
		if exists && current.Claim == r.Claim {
			if table == Router && current.State == "completed" {
				if pendingStart {
					return errors.New("router already completed")
				}
				return nil
			}
			r.Seq = max(r.Seq, current.Seq)
		}
		r.Seq++
		if pendingStart {
			r.PendingStartSeq = r.Seq
		}
		id := r.Claim + ":" + strconv.FormatInt(r.Seq, 10)
		if err := t.Save(table, r.ID, r); err != nil {
			return err
		}
		return t.Save(Outbox, id, map[string]any{"id": id, "claim_id": r.Claim,
			"payload": map[string]any{"seq": r.Seq, "kind": kind, "evidence": evidence}})
	})
}

// UnfinishedSpaces includes local work absent from the first server snapshot.
func (s *Store) UnfinishedSpaces() ([]string, error) {
	rows, err := s.db.Query(`SELECT json_extract(record,'$.space_id') FROM CollabRouter WHERE ` + unfinished +
		` UNION SELECT json_extract(record,'$.space_id') FROM CollabQueue WHERE ` + unfinished +
		` UNION SELECT json_extract(record,'$.space_id') FROM CollabLaunch WHERE ` + unfinished)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var spaces []string
	for rows.Next() {
		var space string
		if err := rows.Scan(&space); err != nil {
			return nil, err
		}
		spaces = append(spaces, space)
	}
	return spaces, rows.Err()
}

func (s *Store) UnfinishedInSpace(table Table, space string) ([]Record, error) {
	if table != Router && table != Queue && table != Launch {
		return nil, errors.New("invalid execution table")
	}
	return readRows(s.db.Query("SELECT id,record FROM "+string(table)+" WHERE "+unfinished+" AND json_extract(record,'$.space_id')=? ORDER BY rowid", space))
}

// EventAcknowledged requires the committed confirmation of this exact record.
// A missing outbox row alone is not proof of a successful delivery.
func (s *Store) EventAcknowledged(claim string, seq int64) (bool, error) {
	if claim == "" || seq <= 0 {
		return false, errors.New("invalid event identity")
	}
	var ack struct {
		Claim string `json:"claim_id"`
		Last  int64  `json:"last_seq"`
	}
	var found bool
	err := s.Transaction(func(tx *Tx) error {
		var err error
		found, err = tx.Get(Events, claim+":"+strconv.FormatInt(seq, 10), &ack)
		return err
	})
	return found && ack.Claim == claim && ack.Last >= seq, err
}
