package outbox

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
)

func TestReplyWaitsForRecoveryAndSkipsReplacedClaim(t *testing.T) {
	db := daemontest.Store(t)
	replies := newReplyQueue(db, &auth.Client{})
	r := model.Execution{ID: "space", Space: "space", State: "running", CredentialPending: true, Spec: model.Spec{Claim: "first"}}
	if err := db.SaveExecution(store.Router, r); err != nil {
		t.Fatal(err)
	}
	reply := model.AgentReply{Space: r.Space, Claim: r.Claim, MessageID: "message", Text: "answer"}
	defer replies.Close()
	replies.RecordReply(reply)
	for _, want := range []string{"pending", "skipped"} {
		if err := replies.flush(t.Context()); err != nil {
			t.Fatal(err)
		}
		key := replyPrefix + reply.MessageID
		if err := db.Transaction(func(tx *store.Tx) error {
			var stored pendingReply
			found, err := tx.Get(store.Host, key, &stored)
			if err != nil {
				return err
			}
			if !found || stored.State != want || want == "pending" && stored.Next == 0 {
				return errors.New("unexpected recovery retry state")
			}
			stored.Next = 0
			return tx.Save(store.Host, key, stored)
		}); err != nil {
			t.Fatal(want, err)
		}
		r.Claim, r.CredentialPending = "replacement", false
		if err := db.SaveExecution(store.Router, r); err != nil {
			t.Fatal(err)
		}
	}
}

type intermittentReplyStore struct {
	*store.Store
	attempts atomic.Int32
	failures int32
}

func (s *intermittentReplyStore) Transaction(apply func(tx *store.Tx) error) error {
	if s.attempts.Add(1) <= s.failures {
		return errors.New("write failed")
	}
	return s.Store.Transaction(apply)
}

func TestReplyRetryWithoutWorkScan(t *testing.T) {
	db := daemontest.Store(t)
	synctest.Test(t, func(t *testing.T) {
		writes := &intermittentReplyStore{Store: db, failures: 1}
		replies := &replyQueue{store: writes, wake: make(chan struct{}, 2)}
		defer replies.Close()
		reply := model.AgentReply{MessageID: "original", Text: "final answer"}
		replies.RecordReply(reply)
		synctest.Wait()
		if writes.attempts.Load() != 1 || len(replies.wake) != 0 || replies.CanAcceptReply(7) || !replies.CanAcceptReply(6) {
			t.Fatal("failed write did not retain exactly one reserved slot")
		}
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if writes.attempts.Load() != 2 || len(replies.wake) != 1 || !replies.CanAcceptReply(7) || replies.CanAcceptReply(8) {
			t.Fatal("retry did not release the slot and notify exactly once")
		}
	})
	checkSavedReply(t, db)
}

func TestReplyRetryKeepsSlotUntilDiagnosticIsDurable(t *testing.T) {
	db := daemontest.Store(t)
	synctest.Test(t, func(t *testing.T) {
		writes := &intermittentReplyStore{Store: db, failures: 4}
		replies := &replyQueue{store: writes, wake: make(chan struct{}, 1)}
		defer replies.Close()
		replies.RecordReply(model.AgentReply{MessageID: "original", Text: "private answer"})
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if writes.attempts.Load() != 4 || replies.CanAcceptReply(7) {
			t.Fatal("expected three failed saves and one failed diagnostic")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if writes.attempts.Load() != 5 || len(replies.wake) != 0 || !replies.CanAcceptReply(7) {
			t.Fatal("diagnostic did not release the slot")
		}
	})
	if rows, err := db.Rows(store.Host); err != nil || len(rows) != 0 {
		t.Fatal("exhausted reply was queued for delivery", err)
	}
	rows, err := db.Rows(store.Diagnostics)
	if err != nil || len(rows) != 1 || rows[0].ID != replyPrefix+"save:"+auth.Digest([]byte("original")) ||
		string(rows[0].JSON) != `{"state":"quarantined"}` {
		t.Fatal("expected exactly one redacted diagnostic", err)
	}
}

func TestReplyCloseDrainsRetryWithoutWaitingForBackoff(t *testing.T) {
	db := daemontest.Store(t)
	synctest.Test(t, func(t *testing.T) {
		writes := &intermittentReplyStore{Store: db, failures: 1}
		replies := &replyQueue{store: writes}
		replies.RecordReply(model.AgentReply{MessageID: "original", Text: "final answer"})
		synctest.Wait()
		start := time.Now()
		replies.Close()
		if writes.attempts.Load() != 2 || !time.Now().Equal(start) || replies.CanAcceptReply(0) {
			t.Fatal("shutdown failed to drain the pending write immediately")
		}
	})
	checkSavedReply(t, db)
}

func checkSavedReply(t *testing.T, db *store.Store) {
	t.Helper()
	var got pendingReply
	if err := db.Transaction(func(tx *store.Tx) error {
		_, err := tx.Get(store.Host, replyPrefix+"original", &got)
		return err
	}); err != nil || got.MessageID != "original" || got.Text != "final answer" || got.State != "pending" {
		t.Fatal("final reply was not saved for the original message", err)
	}
}

func TestWorkerReplyRetriesAfterQueueRestart(t *testing.T) {
	db := daemontest.Store(t)
	synctest.Test(t, func(t *testing.T) {
		var ids []string
		client := &auth.Client{Token: "daemon", HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/v1/collab/spaces/space/workers/member/messages/original/replies" || r.Header.Get("Authorization") != "Bearer daemon" {
				t.Fatalf("unexpected reply route %s %s", r.Method, r.URL.Path)
			}
			var data object
			if json.NewDecoder(r.Body).Decode(&data) != nil || data["session_id"] != "session" || data["membership_epoch"] != float64(3) || data["text"] != "answer" {
				t.Fatal(data)
			}
			ids = append(ids, data["request_id"].(string))
			if len(ids) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("{}"))
		}))}
		q := newReplyQueue(db, client)
		reply := model.AgentReply{Space: "space", Worker: "member", Session: "session", MemberEpoch: 3, MessageID: "original", Text: "answer"}
		q.RecordReply(reply)
		if err := q.flush(t.Context()); err != nil {
			t.Fatal(err)
		}
		q.Close()
		next, err := db.NextReply()
		if err != nil || !next.After(time.Now()) {
			t.Fatalf("missing retry: %v %v", next, err)
		}
		time.Sleep(time.Until(next))
		restarted := newReplyQueue(db, client)
		defer restarted.Close()
		for range 2 {
			restarted.RecordReply(reply)
			if err := restarted.flush(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] {
			t.Fatalf("unexpected request IDs: %v", ids)
		}
	})
}
