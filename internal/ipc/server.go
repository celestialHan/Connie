package ipc

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Server owns the listener. Control, Router and Worker requests have distinct credentials.
type Server struct {
	Socket string
	Token  string
	Handle Handler
	Router RouterHandler
	Worker WorkerHandler
	Stop   context.CancelFunc
}

func (d *Server) Listen() (func() error, error) {
	endpoint, listener, err := ListenWithAgents(d.Socket, d.Token, d.Handle, d.Router, d.Worker)
	if err != nil {
		return nil, err
	}
	served := make(chan error, 1)
	go func() {
		err := endpoint.Serve(listener)
		d.Stop()
		served <- err
	}()

	return func() error {
		// The CLI shutdown request still needs to receive its response after cancellation.
		deadline, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if endpoint.Shutdown(deadline) != nil {
			endpoint.Close()
		}
		err := <-served
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}, nil
}
