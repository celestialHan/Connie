package handler

import (
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"connie/internal/pkg/slogx"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
	"connie/internal/server/service"
	"github.com/gorilla/websocket"
)

const (
	daemonPingInterval    = 20 * time.Second
	daemonPongTimeout     = 60 * time.Second
	daemonWriteTimeout    = 5 * time.Second
	daemonCloseTimeout    = time.Second
	daemonReconnectWindow = 30 * time.Second
)

type collabPeer struct {
	conn    *websocket.Conn
	order   uint64
	closing sync.Once
	wakeup  chan struct{}
}

func (p *collabPeer) close(code int, reason string) {
	p.closing.Do(func() {
		_ = p.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(daemonCloseTimeout))
		_ = p.conn.Close()
	})
}

type wakeupDeclaration struct {
	order   uint64
	enabled bool
}

type wakeupCounters struct {
	attempts, sent, merged, noPeer, unavailable, writeFailed atomic.Uint64
}

type collabHub struct {
	// Serialize replacement and shutdown while allowing disconnected peers to unregister.
	update sync.Mutex
	order  atomic.Uint64
	mu     sync.Mutex
	peers  map[string]*collabPeer
	// Keep the latest accepted order even after its connection leaves.
	accepted map[string]uint64
	// Only unexpected disconnects can establish unreachability.
	lostAt       map[string]time.Time
	closed       bool
	declarations map[string]wakeupDeclaration
	wakeup       wakeupCounters
}

func (h *collabHub) declare(daemon string, order uint64, enabled bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.declarations == nil {
		h.declarations = make(map[string]wakeupDeclaration)
	}
	if current, exists := h.declarations[daemon]; !exists || order > current.order {
		h.declarations[daemon] = wakeupDeclaration{order: order, enabled: enabled}
	}
}

// notify only marks the current peer. Socket I/O belongs to the writer loop.
func (h *collabHub) notify(daemon string) {
	h.wakeup.attempts.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	peer := h.peers[daemon]
	switch {
	case peer == nil:
		h.wakeup.noPeer.Add(1)
	case peer.wakeup == nil || !h.declarations[daemon].enabled:
		h.wakeup.unavailable.Add(1)
	default:
		select {
		case peer.wakeup <- struct{}{}:
		default:
			h.wakeup.merged.Add(1)
		}
	}
}

func (h *collabHub) canSend(daemon string, peer *collabPeer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.peers[daemon] == peer && h.declarations[daemon].enabled
}

func (h *collabHub) register(daemon string, peer *collabPeer) bool {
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
		h.peers = make(map[string]*collabPeer)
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

func (h *collabHub) remove(daemon string, peer *collabPeer, lost bool, now func() time.Time) {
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
		h.lostAt[daemon] = now()
	}
}

func (h *collabHub) activity(daemon string, now func() time.Time) (state, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.peers[daemon] != nil {
		return "online", ""
	}
	if lostAt, ok := h.lostAt[daemon]; ok && now().Sub(lostAt) >= daemonReconnectWindow {
		return "offline", "daemon_unreachable"
	}
	return "offline", ""
}

func (h *collabHub) forgetLoss(daemon string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.lostAt, daemon)
}

func (h *collabHub) CloseAll(reason string) {
	h.update.Lock()
	defer h.update.Unlock()
	h.closed = true
	h.mu.Lock()
	peers := h.peers
	h.peers = nil
	h.accepted = nil
	h.lostAt = nil
	h.declarations = nil
	h.mu.Unlock()

	var closed sync.WaitGroup
	for _, peer := range peers {
		closed.Go(func() { peer.close(4005, reason) })
	}
	closed.Wait()
}

// CloseDaemonConnections drains upgraded connections during HTTP shutdown.
func (s *Server) CloseDaemonConnections() {
	s.collabHub.CloseAll("service_shutdown")
}

func (c *collabCall) connectDaemon(w http.ResponseWriter, r *http.Request, started time.Time) error {
	c.Auth = c.s.config.collab[service.Digest([]byte(c.Secret))]
	daemon := c.Params["daemon"]
	if c.Secret == "" || wirejson.Str(c.Auth, "role") != "daemon" || daemon != wirejson.Str(c.Auth, "daemon_id") {
		return model.Forbidden
	}
	var expires int64
	if wirejson.Has(c.Auth, "expires_at") {
		expires = wirejson.Num(c.Auth, "expires_at")
		if expires <= c.s.now().UnixMilli() {
			c.s.collabHub.forgetLoss(daemon)
			return model.Forbidden
		}
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		len(r.Header.Values("Sec-WebSocket-Protocol")) != 0 {
		return model.Invalid
	}
	// Gorilla clears the inherited HTTP deadlines after Hijack, before
	// writing the handshake with its own deadline.
	var rejected bool
	upgrader := websocket.Upgrader{
		HandshakeTimeout: daemonWriteTimeout,
		Error: func(writer http.ResponseWriter, request *http.Request, status int, reason error) {
			rejected = true
		},
	}
	// A second client can connect as soon as the first sees 101. Assign
	// the order before writing the handshake so late registration cannot
	// replace a newer connection.
	order := c.s.collabHub.order.Add(1)
	version := r.Header.Values(wirejson.WakeupVersionHeader)
	negotiated := c.s.config.wakeup && len(version) == 1 && version[0] == wirejson.WakeupVersion
	headers := w.Header()
	if negotiated {
		headers = headers.Clone()
		headers.Set(wirejson.WakeupVersionHeader, wirejson.WakeupVersion)
	}
	conn, err := upgrader.Upgrade(w, r, headers)
	if err != nil {
		if rejected {
			return model.Invalid
		}
		// A handshake write can fail after Hijack, when HTTP errors
		// can no longer be sent.
		c.logRequest("upgrade", model.Invalid, 0, started)
		return nil
	}
	c.logRequest("upgrade", nil, http.StatusSwitchingProtocols, started)
	defer c.logRequest("disconnect", nil, http.StatusSwitchingProtocols, started)
	peer := &collabPeer{conn: conn, order: order}
	if negotiated {
		peer.wakeup = make(chan struct{}, 1)
	}
	if c.s.collabHub.register(daemon, peer) {
		defer func() { _ = conn.Close() }()
		lost, expired := peer.serve(expires, c.s.now, func() error { return c.s.sendWakeup(daemon, peer) })
		c.s.collabHub.remove(daemon, peer, lost, c.s.now)
		if expired {
			peer.close(4004, "credential_expired")
		}
	}
	return nil
}

func (s *Server) sendWakeup(daemon string, peer *collabPeer) error {
	if !s.config.wakeup || !s.collabHub.canSend(daemon, peer) {
		return nil
	}
	if err := peer.conn.SetWriteDeadline(time.Now().Add(daemonWriteTimeout)); err != nil {
		s.collabHub.wakeup.writeFailed.Add(1)
		return err
	}
	if err := peer.conn.WriteMessage(websocket.TextMessage, []byte(wirejson.WorkAvailable)); err != nil {
		s.collabHub.wakeup.writeFailed.Add(1)
		slogx.Emit(s.logger, slog.LevelDebug, "server", "daemon.wakeup_write_failed")
		return err
	}
	s.collabHub.wakeup.sent.Add(1)
	return nil
}

func (p *collabPeer) serve(expires int64, now func() time.Time, sendWakeup func() error) (lost, expired bool) {
	var expiry <-chan time.Time
	if expires != 0 {
		timer := time.NewTimer(time.UnixMilli(expires).Sub(now()))
		defer timer.Stop()
		expiry = timer.C
	}
	p.conn.SetReadLimit(1024)
	extend := func(payload string) error {
		return p.conn.SetReadDeadline(time.Now().Add(daemonPongTimeout))
	}
	_ = extend("")
	p.conn.SetPongHandler(extend)
	done := make(chan error, 1)
	go func() {
		for {
			if _, _, err := p.conn.ReadMessage(); err != nil {
				done <- err
				return
			}
		}
	}()
	ticker := time.NewTicker(daemonPingInterval)
	ping := func() error {
		return p.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(daemonWriteTimeout))
	}
	defer ticker.Stop()
	return p.serveWrites(done, expiry, ticker.C, ping, sendWakeup)
}

func (p *collabPeer) serveWrites(done <-chan error, expiry, ticks <-chan time.Time, ping, sendWakeup func() error) (lost, expired bool) {
	for {
		select {
		case err := <-done:
			return !websocket.IsCloseError(err, websocket.CloseNormalClosure), false
		case <-expiry:
			return false, true
		case <-ticks:
			if ping() != nil {
				return true, false
			}
		case <-p.wakeup:
			// If both are ready, the outer select may pick the hint.
			select {
			case <-ticks:
				if ping() != nil {
					return true, false
				}
			default:
			}
			if sendWakeup() != nil {
				return true, false
			}
		}
	}
}
