package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPageCommitAndOutboxHeads(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "daemon.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SavePage(Scan{Checkpoint: 3, Page: "next"}, []Record{{"one", json.RawMessage(`{"work_id":"one"}`)}}, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.SavePage(Scan{Checkpoint: 6}, []Record{{"two", json.RawMessage(`{}`)}, {"bad", json.RawMessage(`{`)}}, nil); err == nil {
		t.Fatal("accepted invalid page")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	scan, err := s.Scan()
	if err != nil || scan.Checkpoint != 3 || scan.Page != "next" {
		t.Fatalf("scan %+v, %v", scan, err)
	}
	rows, err := s.Rows(Inbox)
	if err != nil || len(rows) != 1 || rows[0].ID != "one" {
		t.Fatalf("inbox %+v, %v", rows, err)
	}
	now := time.Now()
	err = s.Transaction(func(tx *Tx) error {
		for _, message := range []struct {
			ID, Claim string
			Next      int64
		}{
			{"a1", "a", now.Add(time.Hour).UnixMilli()}, {"a2", "a", 0}, {"b1", "b", 0},
		} {
			if err := tx.Save(Outbox, message.ID, map[string]any{"claim_id": message.Claim, "payload": map[string]int{"seq": 1}, "next_attempt_at": message.Next}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ready, err := s.ReadyOutbox(now)
	if err != nil || len(ready) != 1 || ready[0].ID != "b1" {
		t.Fatalf("ready %+v, %v", ready, err)
	}
	err = s.Transaction(func(tx *Tx) error {
		return tx.Save(Outbox, "a1", map[string]any{"claim_id": "a", "state": "quarantined", "payload": map[string]int{"seq": 1}})
	})
	if err != nil {
		t.Fatal(err)
	}
	ready, err = s.ReadyOutbox(now)
	if err != nil || len(ready) != 2 || ready[0].ID != "a2" {
		t.Fatalf("ready after quarantine %+v, %v", ready, err)
	}
	for _, suffix := range []string{"", "-shm", "-wal"} {
		info, err := os.Stat(path + suffix)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("private db %q: %v, %v", suffix, info, err)
		}
	}
}

func TestCompletionFactsEitherOrder(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "daemon.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, order := range [][]string{{"result", "stopped"}, {"stopped", "result"}} {
		claim := order[0]
		first, second := json.RawMessage(`{"proof":1}`), json.RawMessage(`{"proof":2}`)
		if err = s.ObserveCompletion(claim, order[0], first); err != nil {
			t.Fatal(err)
		}
		if err = s.ConfirmRelease(claim); err == nil {
			t.Fatal("released from just one fact")
		}
		if err = s.ObserveCompletion(claim, order[1], second); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err = s.ConfirmRelease(claim); err != nil {
				t.Fatal(err)
			}
		}
		if err = s.ObserveCompletion(claim, order[0], first); err != nil {
			t.Fatal(err)
		}
		if err = s.ObserveCompletion(claim, order[0], second); err == nil {
			t.Fatal("accepted conflicting evidence")
		}
	}
}

func TestDispatchFiltersHistoryButKeepsInterruptedDeliveries(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(filepath.Join(dir, "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Transaction(func(tx *Tx) error {
		for _, state := range []string{"queued", "delivered", "dispatching", "unknown", "failed", "unsupported"} {
			if err := tx.Save(Inbox, state, map[string]string{"delivery_state": state}); err != nil {
				return err
			}
		}
		return tx.Save(Inbox, "new", map[string]string{"kind": "message"})
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.PendingInbox()
	if err != nil || len(rows) != 3 || rows[0].ID != "queued" || rows[1].ID != "dispatching" || rows[2].ID != "new" {
		t.Fatalf("pending inbox: %v, %v", rows, err)
	}
	all, err := db.Rows(Inbox)
	if err != nil || len(all) != 7 {
		t.Fatal("history needed for deduplication was removed", err)
	}
}
