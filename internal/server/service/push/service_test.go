package push

import (
	"testing"
	"time"
)

// The full WebSocket handshake and close frames are covered in servertest.
type recordingSocket struct {
	Socket
	code   int
	reason string
}

func (s *recordingSocket) Serve(limit int64, expiry <-chan time.Time, receive func(binary bool, frame []byte) error, wake <-chan struct{}, flush func() bool) (lost, expired bool) {
	return true, false
}

func (s *recordingSocket) Close(code int, reason string) {
	s.code, s.reason = code, reason
}

func (s *recordingSocket) expectClose(t *testing.T, code int, reason string) {
	t.Helper()
	if s.code != code || s.reason != reason {
		t.Fatalf("close = %d %q, want %d %q", s.code, s.reason, code, reason)
	}
}

func TestHubRejectsLateHandshakeAfterDisconnect(t *testing.T) {
	const daemon = "daemon-a"
	lostAt := time.Unix(100, 0)
	clock := lostAt
	hub := hub{Now: func() time.Time { return clock }}
	newPeer := func() (*session, *recordingSocket) {
		client := &recordingSocket{}
		peer := hub.NewSession(daemon, 0, nil).(*session)
		peer.conn = client
		return peer, client
	}
	checkActivity := func(wantState, wantReason string) {
		t.Helper()
		if state, reason := hub.Activity(daemon); state != wantState || reason != wantReason {
			t.Fatalf("expected %s / %q, got %s / %q", wantState, wantReason, state, reason)
		}
	}

	early, earlyClient := newPeer()
	late, lateClient := newPeer()
	first, firstClient := newPeer()
	newer, newerClient := newPeer()
	if !hub.register(daemon, first) {
		t.Fatal("initial handshake rejected")
	}
	checkActivity("online", "")
	newer.Serve(newerClient)
	firstClient.expectClose(t, 4002, "daemon_replaced")
	newerClient.expectClose(t, 0, "")
	checkActivity("offline", "")
	reject := func(peer *session, client *recordingSocket) {
		t.Helper()
		if hub.register(daemon, peer) {
			t.Fatalf("late handshake %d accepted", peer.order)
		}
		client.expectClose(t, 4002, "daemon_replaced")
		if got := hub.lostAt[daemon]; !got.Equal(lostAt) {
			t.Fatalf("loss time changed to %v, expected %v", got, lostAt)
		}
	}
	clock = lostAt.Add(daemonReconnectWindow - time.Millisecond)
	checkActivity("offline", "")
	reject(early, earlyClient)
	checkActivity("offline", "")

	clock = lostAt.Add(daemonReconnectWindow)
	checkActivity("offline", "daemon_unreachable")
	reject(late, lateClient)
	checkActivity("offline", "daemon_unreachable")
	duplicate, duplicateClient := newPeer()
	duplicate.order = newer.order
	reject(duplicate, duplicateClient)
	checkActivity("offline", "daemon_unreachable")

	reconnected, reconnectedClient := newPeer()
	if !hub.register(daemon, reconnected) {
		t.Fatal("fresh reconnect rejected")
	}
	checkActivity("online", "")
	if _, ok := hub.lostAt[daemon]; ok {
		t.Fatal("reconnect retained loss time")
	}

	hub.Shutdown()
	reconnectedClient.expectClose(t, 4005, "service_shutdown")
	checkActivity("offline", "")
	if len(hub.accepted) != 0 {
		t.Fatal("shutdown retained accepted orders")
	}
}

func TestWakeSignalsOnlyTargetAndCoalesces(t *testing.T) {
	target, other := make(chan struct{}, 1), make(chan struct{}, 1)
	hub := hub{peers: map[string]*session{"a": {events: target}, "b": {events: other}}}
	hub.Wake("missing")
	hub.Wake("a")
	hub.Wake("a")
	if len(target) != 1 || len(other) != 0 {
		t.Fatalf("pending signals a=%d, b=%d", len(target), len(other))
	}
}
