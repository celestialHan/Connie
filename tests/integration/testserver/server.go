// Package testserver opens the coordination API for cross-component Go tests.
package testserver

import (
	"io"
	"net/http"
	"path/filepath"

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
