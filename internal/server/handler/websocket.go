package handler

import (
	"net/http"
	"time"

	"connie/internal/server/model"

	"github.com/gorilla/websocket"
)

const (
	socketPingInterval = 20 * time.Second
	socketPongTimeout  = 60 * time.Second
	socketWriteTimeout = 5 * time.Second
	socketCloseTimeout = time.Second
)

type webSocket struct {
	conn *websocket.Conn
}

func (s *API) connectDaemon(w http.ResponseWriter, r *http.Request) {
	c := s.beginRequest(w, r, "daemon")
	if c == nil {
		return
	}
	c.Trace.Stage, c.Trace.Operation, c.Route.Status = "upgrade", "connect", http.StatusSwitchingProtocols
	session, err := s.Daemon.ConnectDaemon(c, r, w.Header())
	if err != nil {
		c.Trace.Err = err
		s.finishRequest(w, c)
		return
	}
	socket, rejected := upgradeWebSocket(w, r)
	if rejected {
		c.Trace.Err = model.Invalid
		s.finishRequest(w, c)
		return
	}
	if socket == nil {
		s.logRequest(c, "upgrade", model.Invalid, 0)
		return
	}
	s.logRequest(c, "upgrade", nil, http.StatusSwitchingProtocols)
	defer s.logRequest(c, "disconnect", nil, http.StatusSwitchingProtocols)
	session.Serve(socket)
}

// A failed write after hijacking the connection cannot be reported over HTTP.
func upgradeWebSocket(w http.ResponseWriter, r *http.Request) (socket *webSocket, rejected bool) {
	upgrader := websocket.Upgrader{
		HandshakeTimeout: socketWriteTimeout,
		Error: func(writer http.ResponseWriter, request *http.Request, status int, reason error) {
			rejected = true
		},
	}

	conn, err := upgrader.Upgrade(w, r, w.Header())
	if err != nil {
		return nil, rejected
	}
	return &webSocket{conn: conn}, false
}

func (s *webSocket) Close(code int, reason string) {
	if code != 0 {
		_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(socketCloseTimeout))
	}
	_ = s.conn.Close()
}

func (s *webSocket) Ping(payload string) error {
	return s.conn.WriteControl(websocket.PingMessage, []byte(payload), time.Now().Add(socketWriteTimeout))
}

func (s *webSocket) WriteFrame(binary bool, data []byte, deadline time.Time) error {
	if limit := time.Now().Add(socketWriteTimeout); deadline.IsZero() || limit.Before(deadline) {
		deadline = limit
	}
	if err := s.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	kind := websocket.TextMessage
	if binary {
		kind = websocket.BinaryMessage
	}
	return s.conn.WriteMessage(kind, data)
}

func (s *webSocket) Serve(limit int64, expiry <-chan time.Time, receive func(binary bool, frame []byte) error, wake <-chan struct{}, flush func() bool) (lost, expired bool) {
	s.conn.SetReadLimit(limit)
	extend := func(payload string) error {
		return s.conn.SetReadDeadline(time.Now().Add(socketPongTimeout))
	}
	_ = extend("")
	s.conn.SetPongHandler(extend)
	done := make(chan error, 1)
	go func() {
		for {
			kind, frame, err := s.conn.ReadMessage()
			if err == nil {
				err = receive(kind == websocket.BinaryMessage, frame)
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	ticker := time.NewTicker(socketPingInterval)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return !websocket.IsCloseError(err, websocket.CloseNormalClosure), false
		case <-expiry:
			return false, true
		case <-wake:
			if !flush() {
				return true, false
			}
		case <-ticker.C:
			if s.Ping("") != nil {
				return true, false
			}
		}
	}
}
