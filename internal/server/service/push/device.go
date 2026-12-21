package push

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"connie/internal/protocol/devicerpc"
	"connie/internal/server/model"
)

// Each connection owns its pending requests. A replacement never inherits work.
type deviceLink struct {
	channel *devicerpc.Channel
	closed  chan struct{}
	stop    sync.Once
	writer  chan struct{}
	next    uint64
	mu      sync.Mutex
	pending map[uint64]chan devicerpc.Response
}

func newDeviceLink(channel *devicerpc.Channel) *deviceLink {
	if channel == nil {
		return nil
	}
	link := &deviceLink{channel: channel, closed: make(chan struct{}), writer: make(chan struct{}, 1), pending: make(map[uint64]chan devicerpc.Response)}
	link.writer <- struct{}{}
	return link
}

// The managed process may advertise workbench readiness only after registration
// and an authenticated frame from the paired Server.
func (l *deviceLink) welcome(conn Socket) error {
	defer func() { <-l.writer }()
	l.next = 1
	frame, err := l.channel.EncodeRequest(devicerpc.Request{ID: l.next, Method: "ready"})
	if err != nil {
		return err
	}
	return conn.WriteFrame(true, frame, time.Time{})
}

func (l *deviceLink) close() {
	if l != nil {
		l.stop.Do(func() { close(l.closed) })
	}
}

func (l *deviceLink) receive(binary bool, frame []byte) error {
	if l == nil {
		return nil
	}
	if !binary {
		return errors.New("expected binary device response")
	}
	resp, err := l.channel.DecodeResponse(frame)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if ch := l.pending[resp.ID]; ch != nil {
		delete(l.pending, resp.ID)
		ch <- resp
	}
	return nil
}

func (l *deviceLink) send(ctx context.Context, conn Socket, req devicerpc.Request, result chan devicerpc.Response) (uint64, bool) {
	select {
	case <-ctx.Done():
		return 0, false
	case <-l.closed:
		return 0, false
	case l.writer <- struct{}{}:
	}
	defer func() { <-l.writer }()
	select {
	case <-l.closed:
		return 0, false
	default:
	}
	if ctx.Err() != nil {
		return 0, false
	}
	deadline, _ := ctx.Deadline()
	l.next++
	req.ID, req.Deadline = l.next, deadline.UnixMilli()
	frame, err := l.channel.EncodeRequest(req)
	if err != nil {
		return 0, false
	}
	// One-way event batches share the encrypted writer and sequence,
	// but never occupy a pending RPC slot.
	if result != nil {
		l.mu.Lock()
		if len(l.pending) >= devicerpc.MaxPending {
			l.mu.Unlock()
			return 0, false
		}
		l.pending[req.ID] = result
		l.mu.Unlock()
	}
	if conn.WriteFrame(true, frame, deadline) != nil {
		l.close()
		conn.Close(0, "")
		if result == nil {
			return 0, false
		}
	}
	return req.ID, true
}

func (h *hub) Call(ctx context.Context, daemon string, req devicerpc.Request) (model.Object, int) {
	h.mu.Lock()
	peer := h.peers[daemon]
	h.mu.Unlock()
	unavailable := model.Object{"code": "unavailable"}
	if peer == nil || peer.link == nil {
		return unavailable, 503
	}
	l := peer.link
	ctx, cancel := context.WithTimeout(ctx, devicerpc.Timeout)
	defer cancel()
	result := make(chan devicerpc.Response, 1)
	id, ok := l.send(ctx, peer.conn, req, result)
	if !ok {
		return unavailable, 503
	}
	defer func() { l.mu.Lock(); delete(l.pending, id); l.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return unavailable, 503
	case <-l.closed:
		return unavailable, 503
	case resp := <-result:
		var body model.Object
		if json.Unmarshal(resp.Body, &body) != nil || body == nil || ctx.Err() != nil {
			return unavailable, 503
		}
		h.mu.Lock()
		current := h.peers[daemon] == peer
		h.mu.Unlock()
		if !current {
			return unavailable, 503
		}
		return body, resp.Status
	}
}
