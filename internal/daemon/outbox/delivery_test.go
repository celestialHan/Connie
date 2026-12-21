package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

func TestOutboxPermanentConflictAndIndependentRetry(t *testing.T) {
	s := daemontest.Store(t)
	var delivered []string
	d := &sender{Store: s, Client: &auth.Client{ID: "daemon-a", HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID  string `json:"request_id"`
			Seq int64
		}
		json.NewDecoder(r.Body).Decode(&body)
		delivered = append(delivered, body.ID)
		switch body.ID {
		case "a:1":
			w.WriteHeader(503)
			json.NewEncoder(w).Encode(object{"code": "unavailable"})
		case "b:1":
			w.WriteHeader(409)
			json.NewEncoder(w).Encode(object{"code": "hash_conflict"})
		default:
			json.NewEncoder(w).Encode(object{"last_seq": body.Seq})
		}
	}))}}
	for _, id := range []string{"a", "b", "c"} {
		r := model.Execution{ID: id, Spec: model.Spec{Claim: id}}
		if err := d.Store.StageEvent(store.Queue, r, "started", object{}); err != nil {
			t.Fatal(err)
		}
		if id == "a" {
			r.Seq = 1
			if err := d.Store.StageEvent(store.Queue, r, "stopped", object{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := d.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(delivered, ",") != "a:1,b:1,c:1" {
		t.Fatalf("delivery order %v", delivered)
	}
	var quarantined outgoing
	if err := s.Transaction(func(tx *store.Tx) error { _, err := tx.Get(store.Outbox, "b:1", &quarantined); return err }); err != nil {
		t.Fatal(err)
	}
	if err := d.flushClaim(t.Context(), "b", 1); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("quarantined event was confirmed: %v", err)
	}
	if quarantined.State != "quarantined" {
		t.Fatalf("outbox row %+v", quarantined)
	}
}

func TestStartupFlushIsIndependentOfBlockedClaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := daemontest.Store(t)
	for _, id := range []string{"slow", "startup", "other"} {
		if err := db.StageEvent(store.Queue, model.Execution{ID: id, Spec: model.Spec{Claim: id}}, "started", object{}); err != nil {
			t.Fatal(err)
		}
	}
	blocked, release := make(chan struct{}), make(chan struct{})
	var startup, other atomic.Int32
	s := &sender{Store: db, Client: &auth.Client{HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case serverapi.Route("claims", "slow", "events"):
			close(blocked)
			select {
			case <-ctx.Done():
				return
			case <-release:
			}
		case serverapi.Route("claims", "startup", "events"):
			startup.Add(1)
		case serverapi.Route("claims", "other", "events"):
			other.Add(1)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(object{"last_seq": 1})
	}))}}
	done := make(chan error, 1)
	go func() { done <- s.flush(ctx) }()
	defer func() {
		close(release)
		if err := <-done; err != nil || startup.Load() != 1 || other.Load() != 1 {
			t.Errorf("flush result %v, startup=%d other=%d", err, startup.Load(), other.Load())
		}
	}()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("background flush never started")
	}
	if err := s.flushClaim(ctx, "startup", 1); err != nil || startup.Load() != 1 || other.Load() != 0 {
		t.Fatalf("targeted flush: %v, startup=%d other=%d", err, startup.Load(), other.Load())
	}
}

func TestFlushClaimRequiresMatchingAcknowledgement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := daemontest.Store(t)
		posts := 0
		client := &auth.Client{HTTP: daemontest.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			switch posts {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 2:
				json.NewEncoder(w).Encode(object{"last_seq": 0})
			default:
				json.NewEncoder(w).Encode(object{"last_seq": 1})
			}
		}))}
		out := New(db, client, nil)
		defer out.Close()
		var acks []ClaimAck
		out.BindClaimAcknowledgements(func(ack ClaimAck) { acks = append(acks, ack) })
		r := model.Execution{ID: "s", Space: "s", State: "running", Spec: model.Spec{Work: "wake", Claim: "claim", Session: "router"}}
		if err := db.Transaction(func(tx *store.Tx) error {
			return tx.Save(store.Inbox, r.Work, model.Event{ID: r.Work, Space: r.Space, Kind: "wake"})
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.StageStart(store.Router, &r, object{}); err != nil {
			t.Fatal(err)
		}
		checkInbox := func(want int) {
			t.Helper()
			rows, err := db.PendingInbox()
			if err != nil || len(rows) != want {
				t.Fatalf("pending startup instructions = %d, want %d: %v", len(rows), want, err)
			}
		}
		for attempt := 1; attempt <= 2; attempt++ {
			for range 2 {
				if err := out.FlushClaim(t.Context(), r.Claim, r.PendingStartSeq); !errors.Is(err, ErrUnconfirmed) {
					t.Fatalf("attempt %d: %v", attempt, err)
				}
			}
			if posts != attempt || len(acks) != 0 {
				t.Fatalf("unexpected delivery during backoff: posts=%d acks=%v", posts, acks)
			}
			checkInbox(0)
			time.Sleep(time.Duration(attempt) * time.Second)
		}
		if err := out.FlushClaim(t.Context(), r.Claim, r.PendingStartSeq); err != nil {
			t.Fatal(err)
		}
		if len(acks) != 1 || acks[0] != (ClaimAck{Claim: r.Claim, Kind: "started", Retried: true}) {
			t.Fatalf("wrong startup confirmation: %v", acks)
		}
		if err := out.FlushClaim(t.Context(), r.Claim, r.PendingStartSeq+1); !errors.Is(err, ErrUnconfirmed) {
			t.Fatalf("another event's confirmation was accepted: %v", err)
		}
		checkInbox(1)
		r.PendingStartSeq = 0
		if err := db.SaveExecution(store.Router, r); err != nil {
			t.Fatal(err)
		}
		checkInbox(0)
		if err := db.StageEvent(store.Router, r, "reconcile", object{}); err != nil {
			t.Fatal(err)
		}
		if err := out.FlushClaim(t.Context(), r.Claim, r.Seq); err != nil || posts != 3 {
			t.Fatalf("resuming a confirmed start sent newer events: posts=%d err=%v", posts, err)
		}
	})
}
