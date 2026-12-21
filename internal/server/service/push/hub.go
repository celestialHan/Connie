package push

import (
	"sync"
	"sync/atomic"
	"time"

	"connie/internal/protocol/devicerpc"
)

const daemonReconnectWindow = 30 * time.Second

type session struct {
	hub     *hub
	daemon  string
	expires int64
	conn    Socket
	order   uint64
	closing sync.Once
	link    *deviceLink
	events  chan struct{}
	stream  *eventStream
}

func (p *session) close(code int, reason string) {
	p.closing.Do(func() {
		p.link.close()
		p.conn.Close(code, reason)
	})
}

type hub struct {
	Now func() time.Time

	// Serialize replacement and shutdown while allowing disconnected peers to unregister.
	update sync.Mutex
	order  atomic.Uint64
	mu     sync.Mutex
	peers  map[string]*session
	// Keep the latest accepted order even after its connection leaves.
	accepted map[string]uint64
	// Only unexpected disconnects can establish unreachability.
	lostAt map[string]time.Time
	closed bool
}

func (h *hub) register(daemon string, peer *session) bool {
	h.update.Lock()
	defer h.update.Unlock()
	if h.closed {
		peer.close(4005, "service_shutdown")
		return false
	}
	h.mu.Lock()
	old := h.peers[daemon]
	if order, ok := h.accepted[daemon]; ok && peer.order <= order {
		h.mu.Unlock()
		peer.close(4002, "daemon_replaced")
		return false
	}
	if h.peers == nil {
		h.peers = make(map[string]*session)
		h.accepted = make(map[string]uint64)
	}
	h.peers[daemon] = peer
	h.accepted[daemon] = peer.order
	delete(h.lostAt, daemon)
	h.mu.Unlock()
	if old != nil {
		old.close(4002, "daemon_replaced")
	}
	return true
}

func (h *hub) Wake(daemon string) {
	h.mu.Lock()
	peer := h.peers[daemon]
	h.mu.Unlock()
	if peer != nil {
		select {
		case peer.events <- struct{}{}:
		default:
		}
	}
}

func (h *hub) remove(daemon string, peer *session, lost bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.peers[daemon] != peer {
		return
	}
	delete(h.peers, daemon)
	if lost {
		if h.lostAt == nil {
			h.lostAt = make(map[string]time.Time)
		}
		h.lostAt[daemon] = h.Now()
	}
}

func (h *hub) Activity(daemon string) (state, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.peers[daemon] != nil {
		return "online", ""
	}
	if lostAt, ok := h.lostAt[daemon]; ok && h.Now().Sub(lostAt) >= daemonReconnectWindow {
		return "offline", "daemon_unreachable"
	}
	return "offline", ""
}

func (h *hub) ForgetLoss(daemon string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.lostAt, daemon)
}

func (h *hub) Shutdown() {
	h.update.Lock()
	defer h.update.Unlock()
	h.closed = true
	h.mu.Lock()
	peers := h.peers
	h.peers = nil
	h.accepted = nil
	h.lostAt = nil
	h.mu.Unlock()

	var closed sync.WaitGroup
	for _, peer := range peers {
		closed.Go(func() { peer.close(4005, "service_shutdown") })
	}
	closed.Wait()
}

// Reserve the order before writing the handshake. A late registration must
// never replace a newer connection, even if that connection already left.
func (h *hub) NewSession(daemon string, expires int64, channel *devicerpc.Channel) Session {
	return &session{hub: h, daemon: daemon, expires: expires, order: h.order.Add(1), link: newDeviceLink(channel)}
}

func (p *session) Serve(conn Socket) {
	p.conn = conn
	if !p.hub.register(p.daemon, p) {
		return
	}
	defer p.close(0, "")
	lost, expired := p.runLoop()
	p.hub.remove(p.daemon, p, lost)
	if expired {
		p.close(4004, "credential_expired")
	}
}

func (p *session) runLoop() (lost, expired bool) {
	var expiry <-chan time.Time
	if p.expires != 0 {
		timer := time.NewTimer(time.UnixMilli(p.expires).Sub(p.hub.Now()))
		defer timer.Stop()
		expiry = timer.C
	}
	defer p.link.close()
	limit := int64(1024)
	if p.link != nil {
		if err := p.link.welcome(p.conn); err != nil {
			return true, false
		}
		limit = devicerpc.MaxResponse
	}
	return p.conn.Serve(limit, expiry, p.link.receive, p.events, p.pushEvents)
}
