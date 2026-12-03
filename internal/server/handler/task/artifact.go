package task

import (
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	"io"
	"net/http"
)

func ReadArtifact(r *http.Request) ([]byte, error) {
	if !httpx.ContentType(r, "application/octet-stream") || !httpx.IdentityEncoding(r) {
		return nil, model.Invalid
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, model.MaxArtifact+1))
	if err != nil {
		return nil, model.Invalid
	}
	if len(data) > model.MaxArtifact {
		return nil, model.TooLarge
	}
	return data, nil
}
