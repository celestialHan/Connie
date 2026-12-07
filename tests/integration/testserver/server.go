// Package testserver opens the coordination API for cross-component Go tests.
package testserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"

	"connie/internal/server/handler"
)

type Server interface {
	http.Handler
	io.Closer
}

func Open(config []byte, root string) (Server, error) {
	cfg, err := handler.ParseConfig(config)
	if err != nil {
		return nil, err
	}
	return handler.Open(cfg, filepath.Join(root, "server.db"), filepath.Join(root, "artifacts"), filepath.Join(root, "message-attachments"), handler.Options{})
}

// PipeListener supports HTTP upgrades in tests without binding a TCP port.
type PipeListener struct {
	incoming chan net.Conn
	done     chan struct{}
	once     sync.Once
}

func NewPipeListener() *PipeListener {
	return &PipeListener{incoming: make(chan net.Conn), done: make(chan struct{})}
}

func (l *PipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.incoming:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *PipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *PipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func (l *PipeListener) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.incoming <- server:
		return client, nil
	case <-ctx.Done():
		_ = client.Close()
		_ = server.Close()
		return nil, ctx.Err()
	case <-l.done:
		_ = client.Close()
		_ = server.Close()
		return nil, net.ErrClosed
	}
}
