// Package push delivers committed events and device calls to connected Daemons.
package push

import (
	"context"
	"time"

	"connie/internal/protocol/devicerpc"
	"connie/internal/server/model"
)

type Service interface {
	NewSession(daemon string, expires int64, channel *devicerpc.Channel) Session
	Call(ctx context.Context, daemon string, req devicerpc.Request) (model.Object, int)
	Wake(daemon string)
	Activity(daemon string) (state, reason string)
	ForgetLoss(daemon string)
	Shutdown()
}

type Session interface {
	EnableNotifications()
	EnableStream(secret string, after int64, read EventReader)
	Serve(conn Socket)
}

// Socket owns the transport, including deadlines, heartbeats and frame types.
type Socket interface {
	Serve(limit int64, expiry <-chan time.Time, receive func(binary bool, frame []byte) error, wake <-chan struct{}, flush func() bool) (lost, expired bool)
	WriteFrame(binary bool, data []byte, deadline time.Time) error
	Ping(payload string) error
	Close(code int, reason string)
}

type EventReader func(ctx context.Context, daemon, secret string, after int64) (model.Object, error)

func New(now func() time.Time) Service {
	return &hub{Now: now}
}
