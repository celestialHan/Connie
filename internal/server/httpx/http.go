package httpx

import (
	"errors"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
)

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(wirejson.JSONBytes(v))
}

func SendError(w http.ResponseWriter, err error) {
	var e *model.ResponseError
	if !errors.As(err, &e) {
		e = model.Unavailable
	}
	WriteJSON(w, e.Status, e)
}

func BearerToken(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, value, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !ValidBearer(value) {
		return ""
	}
	return value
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
func EscapedSegments(path string) ([]string, error) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, p := range parts {
		if p == "." || p == ".." {
			return nil, model.Invalid
		}
		v, err := url.PathUnescape(p)
		if err != nil || !wirejson.ID(v) {
			return nil, model.Invalid
		}
		parts[i] = v
	}
	return parts, nil
}

var bearerPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func ValidBearer(v any) bool {
	s, ok := v.(string)
	return ok && bearerPattern.MatchString(s)
}
