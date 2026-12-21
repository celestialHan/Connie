package request

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"connie/internal/protocol"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

func Decode(r *http.Request, input *model.CollabInput) error {
	switch r.Method {
	case http.MethodGet:
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query) != 0 {
			return model.Invalid
		}
	case http.MethodPost:
		body, err := readObject(r, model.MaxEnvelope)
		if err != nil {
			return err
		}
		input.Body = body
		if !protocol.ValidID(body["request_id"]) {
			return model.Invalid
		}
	case http.MethodPut:
		data, err := readBody(r, "application/octet-stream", model.MaxArtifact)
		input.ArtifactBytes = data
		return err
	}
	return nil
}

func DecodeQuery(r *http.Request, input *model.CollabInput, decode func(query url.Values, input *model.CollabInput) error) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return model.Invalid
	}
	return decode(query, input)
}

func ContentType(r *http.Request, expected string) bool {
	values := r.Header.Values("Content-Type")
	if len(values) != 1 {
		return false
	}
	kind, params, err := mime.ParseMediaType(values[0])
	if err != nil || kind != expected {
		return false
	}
	if expected == "multipart/form-data" {
		return len(params) == 1 && params["boundary"] != ""
	}
	if len(params) == 0 {
		return true
	}
	return expected == "application/json" && len(params) == 1 && strings.EqualFold(params["charset"], "utf-8")
}

func IdentityEncoding(r *http.Request) bool {
	values := r.Header.Values("Content-Encoding")
	return len(values) == 0 || (len(values) == 1 && strings.EqualFold(values[0], "identity"))
}

func readBody(r *http.Request, mediaType string, limit int64) ([]byte, error) {
	if !ContentType(r, mediaType) || !IdentityEncoding(r) {
		return nil, model.Invalid
	}
	return ReadLimitedBody(r.Body, limit)
}

func ReadLimitedBody(body io.Reader, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, model.Invalid
	}
	if int64(len(raw)) > limit {
		return nil, model.TooLarge
	}
	return raw, nil
}

func readObject(r *http.Request, limit int64) (model.Object, error) {
	raw, err := readBody(r, "application/json", limit)
	if err != nil {
		return nil, err
	}
	decoded, err := protocol.DecodeJSON(raw)
	body, ok := decoded.(model.Object)
	if err != nil || !ok {
		return nil, model.Invalid
	}
	return body, nil
}

func WriteJSON(w http.ResponseWriter, status int, v any) {
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(protocol.JSONBytes(v))
}

func SendError(w http.ResponseWriter, err error) {
	if err == coordination.StaleCooperativeCredential {
		w.Header().Set("X-Connie-Credential-Stale", "true")
	}
	var e *model.ResponseError
	if !errors.As(err, &e) {
		e = model.Unavailable
	}
	WriteJSON(w, e.Status, e)
}
