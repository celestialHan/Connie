package handler

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"connie/internal/infra/jsonx"
	"connie/internal/infra/slogx"
	"connie/internal/server/handler/agent"
	"connie/internal/server/handler/auth"
	"connie/internal/server/handler/member"
	"connie/internal/server/handler/message"
	"connie/internal/server/handler/request"
	"connie/internal/server/model"
)

// API receives only the capabilities used by HTTP routes.
type API struct {
	Logger      *slog.Logger
	ServerEpoch string
	Execute     request.Executor
	Images      message.ImageHandler
	Daemon      member.Connector
	Login       auth.Login
	Device      agent.Call
}

func (s *API) agentClient() agent.Client {
	return agent.Client{Call: s.Device, Login: s.Login}
}

func (s *API) beginRequest(w http.ResponseWriter, r *http.Request, roles string) *model.CollabInput {
	if s == nil || s.Execute == nil {
		request.SendError(w, model.Forbidden)
		return nil
	}
	w.Header().Set("X-Connie-Server-Epoch", s.ServerEpoch)
	route := model.Route{Method: r.Method, Path: commandID(r.Pattern), Roles: roles, Status: http.StatusOK}
	if strings.HasPrefix(route.Path, model.WorkbenchRoutePrefix) {
		route.Roles = "user"
	}
	return &model.CollabInput{
		Route: route, Params: pathParams(r), Secret: bearerToken(r),
		Trace: model.RequestTrace{Started: time.Now(), Stage: "authenticate"},
	}
}

func (s *API) allowRequest(w http.ResponseWriter, r *http.Request, c *model.CollabInput) (local, allowed bool) {
	isWorkbench := strings.HasPrefix(c.Route.Path, model.WorkbenchRoutePrefix)
	// Even an invalid Authorization header rules out local user access.
	_, hasAuthorization := r.Header["Authorization"]
	local = isWorkbench && !hasAuthorization && isLoopback(r)
	if isWorkbench && s.Login != nil {
		if !local {
			c.Trace.Err = model.Forbidden
			return false, false
		}
		if body, code := s.Login.CheckLogin(r); code != 0 {
			c.Route.Status = code
			request.WriteJSON(w, code, body)
			return false, false
		}
	}
	if (c.Secret == "" && !local) || (isWorkbench && r.Method == http.MethodPost && !originAllowed(r)) {
		c.Trace.Err = model.Forbidden
		return false, false
	}
	return local, true
}

func (s *API) finishRequest(w http.ResponseWriter, c *model.CollabInput) {
	s.logRequest(c, c.Trace.Stage, c.Trace.Err, c.Route.Status)
	if c.Trace.Err != nil {
		request.SendError(w, c.Trace.Err)
	}
}

var bearerPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func bearerToken(r *http.Request) string {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, value, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !bearerPattern.MatchString(value) {
		return ""
	}
	return value
}

// ReadJSONBody preserves the exact bytes needed for callback signature verification.
func (s *API) ReadJSONBody(r *http.Request) ([]byte, error) {
	if !request.ContentType(r, "application/json") || !request.IdentityEncoding(r) {
		return nil, model.UnsupportedMedia
	}
	if r.ContentLength > model.MaxEnvelope {
		return nil, model.TooLarge
	}
	return request.ReadLimitedBody(r.Body, model.MaxEnvelope)
}

func noStore(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

type listenerKey struct{}

// ListenerContext records the bound listener address before net/http
// supplies the per-connection address, which can be loopback on a wildcard listener.
func ListenerContext(ctx context.Context, addr net.Addr) context.Context {
	tcp, ok := addr.(*net.TCPAddr)
	return context.WithValue(ctx, listenerKey{}, ok &&
		(tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) || tcp.IP.Equal(net.IPv6loopback)))
}

func isLoopback(r *http.Request) bool {
	loopback, _ := r.Context().Value(listenerKey{}).(bool)
	return loopback && loopbackHost(r.Host)
}

func loopbackHost(authority string) bool {
	host, _, err := net.SplitHostPort(authority)
	if err != nil {
		host = authority
		if authority == "[::1]" {
			return true
		}
	}
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost") || host == "::1" && err == nil
}

func originAllowed(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	for _, site := range r.Header.Values("Sec-Fetch-Site") {
		for _, value := range strings.Split(site, ",") {
			if strings.EqualFold(strings.TrimSpace(value), "cross-site") {
				return false
			}
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return len(origins) == 1 && loopbackHost(r.Host) && origins[0] == scheme+"://"+r.Host
}

func (s *API) Log(level slog.Level, event string, l model.LogLink, fields ...any) {
	if s.Logger == nil {
		return
	}
	for _, field := range []struct{ key, value string }{
		{"task_id", l.Task}, {"message_id", l.Message}, {"executor_id", l.Executor},
		{"agent_id", l.Agent}, {"threadId", l.Thread},
	} {
		fields = slogx.AppendID(fields, field.key, field.value)
	}
	slogx.Emit(s.Logger, level, "server", event, fields...)
}

type traceKey struct{}

func (s *API) LogRequest(ctx context.Context, level slog.Level, event string, fields ...any) {
	var link model.LogLink
	if trace, ok := ctx.Value(traceKey{}).(*model.RequestTrace); ok {
		link = trace.Link
	}
	s.Log(level, event, link, fields...)
}

func (s *API) WithTrace(ctx context.Context, trace *model.RequestTrace) context.Context {
	return context.WithValue(ctx, traceKey{}, trace)
}

func (s *API) LogResult(operation string, link model.LogLink, err error) {
	if err == nil {
		s.Log(slog.LevelInfo, operation+".accepted", link)
		return
	}
	level, reason, status := logFailure(err)
	s.Log(level, operation+".rejected", link, "reason", reason, "http_status", status)
}

func logFailure(err error) (slog.Level, string, int) {
	reason := "internal_error"
	var classified model.ClassifiedFailure
	if errors.As(err, &classified) {
		reason = classified.Reason
	}
	for _, known := range []*model.ResponseError{model.Invalid, model.InvalidDisplayName, model.UnsupportedVersion, model.Forbidden,
		model.NotFound, model.WrongMethod, model.Conflict, model.NotReady, model.Expired, model.TooLarge,
		model.UnsupportedMedia, model.Unavailable} {
		if errors.Is(err, known) {
			if reason == "internal_error" {
				reason = known.Code
				if known == model.Forbidden {
					reason = "outside_scope"
				}
			}
			if known.Status >= 500 {
				return slog.LevelError, reason, known.Status
			}
			return slog.LevelWarn, reason, known.Status
		}
	}
	return slog.LevelError, reason, 503
}

func (s *API) traced(serve func(w http.ResponseWriter, r *http.Request, trace *model.RequestTrace) error) http.HandlerFunc {
	return noStore(func(w http.ResponseWriter, r *http.Request) {
		trace := model.RequestTrace{Operation: "http"}
		r = r.WithContext(s.WithTrace(r.Context(), &trace))
		if err := serve(w, r, &trace); err != nil {
			s.LogResult(trace.Operation, trace.Link, err)
			request.SendError(w, err)
		}
	})
}

func (s *API) logRequest(c *model.CollabInput, stage string, err error, status int) {
	operation := "authenticate"
	if stage != "authenticate" {
		operation = c.Trace.Operation
		if operation == "" || strings.HasPrefix(c.Route.Path, model.WorkbenchRoutePrefix) {
			operation = "write"
			if c.Route.Method == http.MethodGet {
				operation = "read"
			}
		}
	}
	level, reason, result := slog.LevelInfo, "ok", "accepted"
	if err != nil {
		level, reason, status = logFailure(err)
		result = "rejected"
	} else if status >= 500 {
		level, reason, result = slog.LevelError, "unavailable", "failed"
	} else if status >= 400 {
		level, reason, result = slog.LevelWarn, "invalid_request", "rejected"
		switch status {
		case http.StatusUnauthorized:
			reason = "unauthorized"
		case http.StatusForbidden:
			reason = "outside_scope"
		case http.StatusConflict:
			reason = "not_ready"
		case http.StatusGone:
			reason = "expired"
		}
	}
	fields := []any{"operation", operation, "stage", stage, "result", result, "reason", reason,
		"http_status", status, "elapsed_ms", time.Since(c.Trace.Started).Milliseconds()}
	for _, pair := range []struct{ label, value string }{
		{"space_id", firstCollabID(c.Params["space"], jsonx.Str(c.Space, "space_id"), jsonx.Str(c.Auth, "space_id"), jsonx.Str(c.Result, "space_id"))},
		{"claim_id", firstCollabID(c.Params["claim"], jsonx.Str(c.Body, "claim_id"), jsonx.Str(c.Auth, "claim_id"), jsonx.Str(c.Result, "claim_id"))},
		{"spawn_id", firstCollabID(c.Params["spawn"], jsonx.Str(c.Result, "spawn_id"))}, {"request_id", jsonx.Str(c.Body, "request_id")},
		{"daemon_id", firstCollabID(jsonx.Str(c.Auth, "daemon_id"), c.Params["daemon"])},
	} {
		fields = slogx.AppendID(fields, pair.label, pair.value)
	}
	s.Log(level, "collab.request", model.LogLink{}, fields...)
}

func firstCollabID(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
