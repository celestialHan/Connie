package push

import (
	"context"
	"encoding/json"
	"time"

	"connie/internal/protocol/devicerpc"
)

const eventTimeout = 5 * time.Second

func (p *session) EnableNotifications() {
	p.events = make(chan struct{}, 1)
}

func (p *session) EnableStream(secret string, after int64, read EventReader) {
	p.stream = &eventStream{secret: secret, after: after, read: read}
}

// after is the last range sent on this connection, never a durable ACK.
// A Daemon with a different checkpoint must reconcile over HTTP.
type eventStream struct {
	read   EventReader
	secret string
	after  int64
}

func (p *session) pushEvents() bool {
	if p.stream == nil {
		return p.requestSync()
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	batch, err := p.stream.read(ctx, p.daemon, p.stream.secret, p.stream.after)
	if err != nil {
		return p.requestSync()
	}
	if batch == nil {
		return true
	}
	through, ok := batch["checkpoint_after"].(int64)
	if !ok || through < p.stream.after {
		return p.requestSync()
	}
	p.stream.after = through
	if batch["resync"] == true {
		return p.requestSync()
	}
	raw, err := json.Marshal(batch)
	if err != nil || len(raw) > devicerpc.MaxRequest-512 {
		return p.requestSync()
	}
	frame := devicerpc.Request{Method: "events", Events: raw}
	if p.link != nil {
		_, ok := p.link.send(ctx, p.conn, frame, nil)
		return ok
	}
	data, err := json.Marshal(frame)
	return err == nil && p.conn.WriteFrame(false, data, time.Time{}) == nil
}

func (p *session) requestSync() bool {
	return p.conn.Ping(devicerpc.LegacyEventPing) == nil
}
