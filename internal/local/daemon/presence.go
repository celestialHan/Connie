package daemon

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"connie/internal/local/collabclient"
	"connie/internal/local/identity"
	"connie/internal/pkg/slogx"
	"connie/internal/pkg/wirejson"
	"github.com/gorilla/websocket"
)

const presenceIdleTimeout = 75 * time.Second

func (d *Daemon) maintainPresence(ctx context.Context, logger *slog.Logger, dialer *websocket.Dialer, requestScan func()) {
	scheme, authority, _ := strings.Cut(d.HTTP.Origin(), "://")
	address := "ws" + strings.TrimPrefix(strings.ToLower(scheme), "http") + "://" + authority + collabclient.Route("daemons", d.ID, "connect")
	headers := http.Header{
		"Authorization":              {"Bearer " + d.Token},
		wirejson.WakeupVersionHeader: {wirejson.WakeupVersion},
	}
	attempts := 0
	for ctx.Err() == nil {
		conn, response, err := dialer.DialContext(ctx, address, headers)
		if err == nil {
			attempts = 0
			d.refreshCapabilities.Store(true)
			requestScan()
			version := response.Header.Values(wirejson.WakeupVersionHeader)
			negotiated := len(version) == 1 && version[0] == wirejson.WakeupVersion
			err = readPresence(ctx, conn, logger, negotiated, requestScan)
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
			logDaemonPresence(logger, "denied")
			return
		case closeErr != nil && closeErr.Code == 4002:
			logDaemonPresence(logger, "daemon_replaced")
			return
		case closeErr != nil && closeErr.Code == 4004:
			logDaemonPresence(logger, "credential_expired")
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

func (d *Daemon) declareCapabilities(ctx context.Context) error {
	c := d.Host.Probe()
	caps := object{"ws_wakeup": true, "http_fallback": true, "resume": c.Resume,
		"orphan_reconcile": c.Resume || c.Exclusive, "visible_spawn": c.Visible, "background_spawn": c.BackgroundSpawn,
		"bind_existing": c.BindExisting, "steer_supported": c.Steer, "exclusive_turn": c.Exclusive, "input_busy": c.InputBusy,
		"tools": []string{"codex"}, "host_mode": d.Mode}
	return d.post(ctx, d.path()+"/capabilities", identity.ID(), object{"capabilities": caps}, nil)
}

func presenceRetryDelay(attempts int) time.Duration {
	base := min(30*time.Second, time.Second<<min(attempts, 5))
	jittered := time.Duration(float64(base) * (0.8 + 0.4*rand.Float64()))
	return max(time.Second, min(30*time.Second, jittered))
}

func logDaemonPresence(logger *slog.Logger, reason string) {
	slogx.Emit(logger, slog.LevelWarn, "daemon", "daemon.presence_stopped", "reason", reason)
}

func readPresence(ctx context.Context, conn *websocket.Conn, logger *slog.Logger, negotiated bool, requestScan func()) error {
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

	conn.SetReadLimit(1024)
	refresh := func(payload string) error {
		return conn.SetReadDeadline(time.Now().Add(presenceIdleTimeout))
	}
	_ = refresh("")
	conn.SetPongHandler(refresh)
	conn.SetPingHandler(func(payload string) error {
		if err := refresh(""); err != nil {
			return err
		}
		return conn.WriteControl(websocket.PongMessage, []byte(payload), time.Now().Add(5*time.Second))
	})
	var lastInvalid time.Time
	for {
		kind, payload, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if !negotiated {
			_ = refresh("")
			continue
		}
		if kind == websocket.TextMessage && wirejson.IsWorkAvailable(payload) {
			slogx.Emit(logger, slog.LevelDebug, "daemon", "daemon.wakeup_received")
			requestScan()
		} else if time.Since(lastInvalid) >= time.Minute {
			lastInvalid = time.Now()
			slogx.Emit(logger, slog.LevelWarn, "daemon", "daemon.wakeup_invalid")
		}
	}
}
