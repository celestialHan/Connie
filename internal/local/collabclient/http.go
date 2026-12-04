package collabclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var ErrResponseTooLarge = errors.New("server response exceeds size limit")

type HTTP struct {
	origin string
	client *http.Client
}

func NewWithClient(origin string, client *http.Client) *HTTP {
	return &HTTP{origin: origin, client: client}
}

func New(origin string) (*HTTP, error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid server origin")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DisableCompression = true
	return &HTTP{strings.TrimSuffix(origin, "/"), &http.Client{
		Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(request *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type HTTPError struct {
	Status          int
	Code            string
	RetryAfter      time.Duration
	CredentialStale bool
}

func IsAuthRejection(err error) bool {
	var fault *HTTPError
	return errors.As(err, &fault) && (fault.Status == http.StatusUnauthorized || fault.Status == http.StatusForbidden && fault.CredentialStale)
}

func (e *HTTPError) Error() string { return fmt.Sprintf("server returned HTTP %d", e.Status) }

func (c *HTTP) Origin() string { return c.origin }

func (c *HTTP) Request(ctx context.Context, method, path, token string, payload any, limit int) (json.RawMessage, error) {
	return c.request(ctx, method, path, token, payload, limit, true)
}

func (c *HTTP) GetBytes(ctx context.Context, path, token string, limit int) ([]byte, error) {
	return c.request(ctx, http.MethodGet, path, token, nil, limit, false)
}

func (c *HTTP) request(ctx context.Context, method, path, token string, payload any, limit int, jsonResponse bool) ([]byte, error) {
	var body io.Reader
	contentType := "application/json"
	if raw, ok := payload.([]byte); ok {
		body = bytes.NewReader(raw)
		contentType = "application/octet-stream"
	} else if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, errors.New("invalid request path")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, body)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if enc := res.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return nil, errors.New("unexpected content encoding")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var fault struct{ Code string }
		if len(raw) > limit || json.Unmarshal(raw, &fault) != nil {
			fault.Code = ""
		}
		retry := res.Header.Get("Retry-After")
		seconds, _ := strconv.Atoi(retry)
		wait := time.Duration(max(0, min(seconds, 24*60*60))) * time.Second
		if date, e := http.ParseTime(retry); e == nil {
			wait = max(0, min(time.Until(date), 24*time.Hour))
		}
		return nil, &HTTPError{Status: res.StatusCode, Code: fault.Code, RetryAfter: wait,
			CredentialStale: res.Header.Get("X-Connie-Credential-Stale") == "true"}
	}
	if res.StatusCode == http.StatusNoContent && len(raw) == 0 {
		return json.RawMessage("null"), nil
	}
	if len(raw) > limit {
		return nil, ErrResponseTooLarge
	}
	if jsonResponse && !json.Valid(raw) {
		return nil, errors.New("invalid server response")
	}
	return raw, nil
}

func Route(parts ...string) string {
	escaped := make([]string, len(parts))
	for n, part := range parts {
		escaped[n] = url.PathEscape(part)
	}
	return "/v1/collab/" + strings.Join(escaped, "/")
}
