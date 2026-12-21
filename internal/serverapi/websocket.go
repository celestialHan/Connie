package serverapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connie/internal/infra/slogx"
	"connie/internal/protocol/devicerpc"
	"github.com/gorilla/websocket"
)

// DeviceAccess is derived from the local pairing, never from an incoming frame.
// The dispatcher does not need the pairing key.
type DeviceAccess struct {
	Local  bool
	Google bool
	Allow  []string
}

func (a *DeviceAccess) Allows(permission string) bool {
	return a.Local || slices.Contains(a.Allow, permission)
}

type DeviceHandler func(ctx context.Context, access *DeviceAccess, request devicerpc.Request) (any, int)

// EventFeed hands frames to the Engine without waiting for local I/O.
type EventFeed struct {
	Checkpoint func() (int64, error)
	Receive    func(batch json.RawMessage)
	Resync     func()
}

type WebSocket struct {
	origin, daemon, token string
	logger                *slog.Logger
	pair                  *devicerpc.Pairing
	access                *DeviceAccess
	online                atomic.Bool
	push                  atomic.Bool
	handle                DeviceHandler
	feed                  EventFeed
}

type WebSocketConfig struct {
	Home, Origin, DaemonID, Token string
	Logger                        *slog.Logger
	Handle                        DeviceHandler
	Feed                          EventFeed
}

func NewWebSocket(cfg WebSocketConfig) (*WebSocket, error) {
	pair, err := devicerpc.Load(cfg.Home)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if cfg.Feed.Resync == nil {
		cfg.Feed.Resync = func() {}
	}
	d := &WebSocket{
		origin: cfg.Origin, daemon: cfg.DaemonID, token: cfg.Token,
		logger: cfg.Logger, handle: cfg.Handle, feed: cfg.Feed,
	}
	if pair != nil && pair.Origin == cfg.Origin && pair.Daemon == cfg.DaemonID {
		d.pair = pair
		// devicerpc.Load accepts plain HTTP only for loopback origins.
		d.access = &DeviceAccess{Local: strings.HasPrefix(pair.Origin, "http://"), Google: pair.Google, Allow: slices.Clone(pair.Allow)}
	}
	return d, nil
}

func (d *WebSocket) EventPush() bool { return d.push.Load() }

const presenceIdleTimeout = 75 * time.Second

// An unpaired daemon can run locally without a device handshake.
func (d *WebSocket) Ready() bool { return d.pair == nil || d.online.Load() }

func (d *WebSocket) Run(ctx context.Context) {
	scheme, authority, _ := strings.Cut(d.origin, "://")
	address := "ws" + strings.TrimPrefix(strings.ToLower(scheme), "http") + "://" + authority + Route("daemons", d.daemon, "connect")
	headers := http.Header{"Authorization": {"Bearer " + d.token}}
	headers.Set(devicerpc.EventProtocolHeader, devicerpc.LegacyEventPing)
	dialer := websocket.Dialer{Proxy: nil, HandshakeTimeout: 10 * time.Second}
	attempts := 0
	for ctx.Err() == nil {
		headers.Del(devicerpc.EventAfterHeader)
		if d.feed.Checkpoint != nil && d.feed.Receive != nil {
			if after, err := d.feed.Checkpoint(); err == nil {
				headers.Set(devicerpc.EventAfterHeader, strconv.FormatInt(after, 10))
			}
		}
		if d.pair != nil {
			headers.Set(devicerpc.Header, devicerpc.Nonce())
		}
		conn, response, err := dialer.DialContext(ctx, address, headers)
		if err == nil {
			attempts = 0
			channel := d.pair.Channel(headers.Get(devicerpc.Header), response.Header.Get(devicerpc.Header))
			protocol := response.Header.Get(devicerpc.EventProtocolHeader)
			stream := protocol == devicerpc.EventStream && headers.Get(devicerpc.EventAfterHeader) != "" && (d.pair == nil || channel != nil)
			d.push.Store(protocol == devicerpc.LegacyEventPing || stream)
			d.feed.Resync()
			err = d.receiveWebSocket(ctx, conn, channel, stream)
			d.push.Store(false)
			d.feed.Resync()
		}
		if response != nil {
			_ = response.Body.Close()
		}
		if ctx.Err() != nil {
			return
		}
		var closeErr *websocket.CloseError
		errors.As(err, &closeErr)
		switch {
		case response != nil && response.StatusCode == http.StatusForbidden:
			logDaemonPresence(d.logger, "denied")
			return
		case closeErr != nil && closeErr.Code == 4002:
			logDaemonPresence(d.logger, "daemon_replaced")
			return
		case closeErr != nil && closeErr.Code == 4004:
			logDaemonPresence(d.logger, "credential_expired")
			return
		}
		delay := presenceRetryDelay(attempts)
		attempts = min(attempts+1, 5)
		if closeErr != nil && closeErr.Code == 4005 {
			delay = 200 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func presenceRetryDelay(attempts int) time.Duration {
	base := min(30*time.Second, time.Second<<min(attempts, 5))
	jittered := time.Duration(float64(base) * (0.8 + 0.4*rand.Float64()))
	return max(time.Second, min(30*time.Second, jittered))
}

func logDaemonPresence(logger *slog.Logger, reason string) {
	slogx.Emit(logger, slog.LevelWarn, "daemon", "daemon.presence_stopped", "reason", reason)
}

func (d *WebSocket) receiveWebSocket(ctx context.Context, conn *websocket.Conn, channel *devicerpc.Channel, stream bool) error {
	ctx, cancel := context.WithCancel(ctx)
	calls := &deviceCalls{remote: d, stream: stream, conn: conn, channel: channel, slots: make(chan struct{}, devicerpc.MaxPending)}
	defer func() { d.online.Store(false); cancel(); calls.workers.Wait() }()

	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1000, "client_shutdown"), time.Now().Add(time.Second))
		_ = conn.Close()
	})
	defer func() {
		if !stop() {
			<-stopped
		}
		_ = conn.Close()
	}()

	if channel == nil && !stream {
		conn.SetReadLimit(1024)
	} else {
		conn.SetReadLimit(devicerpc.MaxRequest)
	}
	refresh := func(payload string) error {
		return conn.SetReadDeadline(time.Now().Add(presenceIdleTimeout))
	}
	_ = refresh("")
	conn.SetPongHandler(refresh)
	conn.SetPingHandler(func(payload string) error {
		if payload == devicerpc.LegacyEventPing && d.push.Load() {
			d.feed.Resync()
		}
		if err := refresh(""); err != nil {
			return err
		}
		return conn.WriteControl(websocket.PongMessage, []byte(payload), time.Now().Add(5*time.Second))
	})
	for {
		kind, frame, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if channel != nil || stream {
			if err := calls.receive(ctx, kind, frame); err != nil {
				return err
			}
		}
		_ = refresh("")
	}
}

// Read continuously for heartbeats while discovery or registration is running.
// No queue is kept across disconnects.
type deviceCalls struct {
	stream  bool
	remote  *WebSocket
	conn    *websocket.Conn
	channel *devicerpc.Channel
	last    uint64
	slots   chan struct{}
	workers sync.WaitGroup
	writer  sync.Mutex
}

func (c *deviceCalls) receive(ctx context.Context, kind int, frame []byte) error {
	if c.channel == nil {
		var req devicerpc.Request
		if !c.stream || kind != websocket.TextMessage || json.Unmarshal(frame, &req) != nil || req.Method != "events" || len(req.Events) == 0 {
			return errors.New("unexpected event frame")
		}
		c.remote.feed.Receive(req.Events)
		return nil
	}
	if kind != websocket.BinaryMessage {
		return errors.New("unexpected device frame")
	}
	req, err := c.channel.DecodeRequest(frame, c.last)
	if err != nil {
		return err
	}
	if c.last == 0 {
		if req.Method != "ready" || req.ID != 1 {
			return errors.New("missing device welcome")
		}
		c.last = req.ID
		c.remote.online.Store(true)
		return nil
	}
	c.last = req.ID
	if req.Method == "events" {
		if !c.stream || len(req.Events) == 0 {
			return errors.New("unexpected encrypted event frame")
		}
		c.remote.feed.Receive(req.Events)
		return nil
	}
	deadline := time.UnixMilli(req.Deadline)
	if deadline.After(time.Now().Add(devicerpc.Timeout + time.Second)) {
		return errors.New("invalid device deadline")
	}
	select {
	case c.slots <- struct{}{}:
	default:
		return errors.New("device busy")
	}
	c.workers.Go(func() {
		defer func() { <-c.slots }()
		ctx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		body, status := c.remote.handle(ctx, c.remote.access, req)
		if ctx.Err() != nil {
			return
		}
		raw, err := json.Marshal(body)
		if err != nil {
			raw, status = []byte(`{"code":"unavailable"}`), 503
		}
		out, err := c.channel.EncodeResponse(devicerpc.Response{ID: req.ID, Status: status, Body: raw})
		if err != nil {
			out, err = c.channel.EncodeResponse(devicerpc.Response{ID: req.ID, Status: 503, Body: json.RawMessage(`{"code":"unavailable"}`)})
		}
		c.writer.Lock()
		defer c.writer.Unlock()
		if ctx.Err() != nil {
			return
		}
		if err != nil || c.conn.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil || c.conn.WriteMessage(websocket.BinaryMessage, out) != nil {
			_ = c.conn.Close()
		}
	})
	return nil
}
