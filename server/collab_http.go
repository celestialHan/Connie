package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"connie/server/pkg/log"
)

type collabRoute struct {
	method, path, roles string
	status              int
}

const workbenchRoutePrefix = "workbench/"

const daemonConnectRoute = "daemons/:daemon/connect"
const cooperativeMembershipRoute = "spaces/:space/cooperative-membership"
const localSessionsRoute = "spaces/:space/local-sessions"
const localSessionAttachRoute = localSessionsRoute + "/attach"
const routerInboxRoute = "spaces/:space/inbox"
const routerInboxItemRoute = routerInboxRoute + "/:item"
const routerInboxAckRoute = routerInboxItemRoute + "/ack"
const workerInboxRoute = "spaces/:space/workers/:worker/inbox"
const workerInboxItemRoute = workerInboxRoute + "/:item"
const workerInboxAckRoute = workerInboxItemRoute + "/ack"
const workerMessageRoute = "spaces/:space/workers/:worker/messages"

var collabRoutes = []collabRoute{
	{"POST", "spaces", "worker user", 201},
	{"GET", "spaces", "user", 200},
	{"GET", "spaces/:space", "worker router user", 200},
	{"POST", deleteSpaceRoute, "user", 200},
	{"POST", "spaces/:space/cooperative-registrations", "daemon", 200},
	{"POST", cooperativeMembershipRoute, "daemon", 200},
	{"POST", "spaces/:space/tasks/:task/cooperative-prepare", "daemon", 200},
	{"GET", routerInboxRoute, "router", 200},
	{"GET", routerInboxItemRoute, "router", 200},
	{"POST", routerInboxAckRoute, "router", 200},
	{"GET", workerInboxRoute, "worker", 200},
	{"GET", workerInboxItemRoute, "worker", 200},
	{"POST", workerInboxAckRoute, "worker", 200},
	{"POST", workerMessageRoute, "router", 202},
	{"POST", "spaces/:space/workers/:worker/claims", "worker", 200},
	{"POST", "spaces/:space/attachments", "worker", 201},
	{"POST", "spaces/:space/workers/:worker/detach", "worker", 202},
	{"POST", "spaces/:space/wake", "worker", 202},
	{"GET", "spaces/:space/workers", "router user", 200},
	{"GET", "spaces/:space/log", "router user", 200},
	{"GET", "spaces/:space/artifacts", "router user", 200},
	{"GET", "spaces/:space/tasks", "user", 200},
	{"GET", "spaces/:space/tasks/:task", "user", 200},
	{"POST", "spaces/:space/messages", "user", 202},
	{"POST", "spaces/:space/messages/:item/replies", "router", 202},
	{"POST", "spaces/:space/inbox/:item/replies", "user", 202},
	{"POST", "spaces/:space/tasks", "router", 202},
	{"POST", "spaces/:space/tasks/:task/steer", "router", 202},
	{"POST", "spaces/:space/tasks/:task/cancel", "router", 202},
	{"POST", "spaces/:space/tasks/:task/reports", "worker", 200},
	{"POST", "spaces/:space/tasks/:task/artifacts", "worker", 201},
	{"PUT", "spaces/:space/tasks/:task/artifacts/:artifact", "worker", 204},
	{"POST", "spaces/:space/questions", "worker", 202},
	{"POST", "spaces/:space/decisions", "router", 202},
	{"POST", "spaces/:space/finish", "router", 200},
	{"POST", "spaces/:space/spawns", "router", 202},
	{"GET", "spaces/:space/spawns/:spawn", "worker router user", 200},
	{"GET", "approvals", "user", 200},
	{"POST", "approvals/:spawn", "user", 200},
	{"POST", "daemons/:daemon/capabilities", "daemon", 200},
	{"GET", daemonConnectRoute, "daemon", 101},
	{"GET", "daemons/:daemon/work", "daemon", 200},
	{"POST", "daemons/:daemon/receipts", "daemon", 200},
	{"POST", "claims", "daemon", 200},
	{"POST", "claims/:claim/events", "daemon", 200},
	{"POST", "spawns/:spawn/consume", "daemon", 200},
	{"POST", "tokens", "daemon", 200},
	{"GET", "wake", "worker router user daemon", 409},
	{"POST", workbenchRoutePrefix + "spaces", "user", 201},
	{"GET", workbenchRoutePrefix + "spaces", "user", 200},
	{"GET", workbenchRoutePrefix + "spaces/:space", "user", 200},
	{"POST", workbenchRoutePrefix + deleteSpaceRoute, "user", 200},
	{"POST", workbenchRoutePrefix + localSessionsRoute, "user", 200},
	{"POST", workbenchRoutePrefix + localSessionAttachRoute, "user", 200},
	{"GET", workbenchRoutePrefix + "spaces/:space/workers", "user", 200},
	{"GET", workbenchRoutePrefix + "spaces/:space/log", "user", 200},
	{"GET", workbenchRoutePrefix + "spaces/:space/artifacts", "user", 200},
	{"GET", workbenchRoutePrefix + "spaces/:space/tasks", "user", 200},
	{"GET", workbenchRoutePrefix + "spaces/:space/tasks/:task", "user", 200},
	{"POST", workbenchRoutePrefix + "spaces/:space/messages", "user", 202},
	{"POST", workbenchRoutePrefix + "spaces/:space/inbox/:item/replies", "user", 202},
	{"GET", workbenchRoutePrefix + "spaces/:space/spawns/:spawn", "user", 200},
	{"GET", workbenchRoutePrefix + "approvals", "user", 200},
	{"POST", workbenchRoutePrefix + "approvals/:spawn", "user", 200},
}

func matchCollab(method string, segments []string) (collabRoute, map[string]string, error) {
	err := error(notFound)
	for _, route := range collabRoutes {
		parts := strings.Split(route.path, "/")
		if len(parts) != len(segments) {
			continue
		}
		params := map[string]string{}
		for i, part := range parts {
			if strings.HasPrefix(part, ":") {
				params[part[1:]] = segments[i]
			} else if part != segments[i] {
				params = nil
				break
			}
		}
		if params != nil {
			if route.method == method {
				return route, params, nil
			}
			err = wrongMethod
		}
	}
	return collabRoute{}, nil, err
}

type collabCall struct {
	s                               *Server
	tx                              *sql.Tx
	auth, body, space, task, result Object
	p                               map[string]string
	route                           collabRoute
	secret                          string
	now, after                      int64
	workPage                        string
	workLimit                       int
	bytes                           []byte
}

type workbenchListenerKey struct{}

// WorkbenchListenerContext records the bound listener address before net/http
// supplies the per-connection address, which can be loopback on a wildcard listener.
func WorkbenchListenerContext(ctx context.Context, addr net.Addr) context.Context {
	tcp, ok := addr.(*net.TCPAddr)
	return context.WithValue(ctx, workbenchListenerKey{}, ok &&
		(tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) || tcp.IP.Equal(net.IPv6loopback)))
}

func loopbackWorkbench(r *http.Request) bool {
	loopback, _ := r.Context().Value(workbenchListenerKey{}).(bool)
	return loopback && loopbackWorkbenchHost(r.Host)
}

func loopbackWorkbenchHost(authority string) bool {
	host, _, err := net.SplitHostPort(authority)
	if err != nil {
		host = authority
		if authority == "[::1]" {
			return true
		}
	}
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost") || host == "::1" && err == nil
}

func workbenchOriginAllowed(r *http.Request) bool {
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
	return len(origins) == 1 && loopbackWorkbenchHost(r.Host) && origins[0] == scheme+"://"+r.Host
}

func (s *Server) serveCollab(w http.ResponseWriter, r *http.Request) (outErr error) {
	w.Header().Set("X-Connie-Server-Epoch", s.serverEpoch)
	started := time.Now()
	c := collabCall{s: s, secret: token(r)}
	stage := "authenticate"
	var status int
	defer func() {
		if stage != "upgrade" || outErr != nil {
			c.logRequest(stage, outErr, status, started)
		}
	}()
	routeErr := c.matchRequest(r)
	if c.route.path == daemonConnectRoute {
		stage = "upgrade"
	}
	if len(r.CookiesNamed(observerCookie)) != 0 {
		return forbidden
	}
	if stage == "upgrade" {
		return c.connectDaemon(w, r, started)
	}
	workbench := strings.HasPrefix(c.route.path, workbenchRoutePrefix)
	_, hasAuthorization := r.Header["Authorization"]
	localUser := workbench && !hasAuthorization && loopbackWorkbench(r)
	localSessions := c.route.path == workbenchRoutePrefix+localSessionsRoute || c.route.path == workbenchRoutePrefix+localSessionAttachRoute
	if localSessions && (!localUser || s.workbenchSessions == nil) {
		return forbidden
	}
	if c.secret == "" && !localUser {
		return forbidden
	}
	if workbench && r.Method == http.MethodPost && !workbenchOriginAllowed(r) {
		return forbidden
	}
	decodeErr := routeErr
	if decodeErr == nil {
		decodeErr = c.decodeRequest(r)
	}
	var rejection error
	err := s.transact(r.Context(), func(tx *sql.Tx) error {
		c.tx, c.now = tx, s.now().UnixMilli()
		if localUser {
			c.auth = Object{"role": "user", "subject": "local-user"}
		} else if err := c.authenticate(); err != nil {
			return err
		}
		c.logRequest("authenticate", nil, 200, started)
		stage = "authorize"
		if c.route.path == "" {
			return decodeErr
		}
		if !strings.Contains(" "+c.route.roles+" ", " "+str(c.auth, "role")+" ") {
			return forbidden
		}
		// The matched route enforces its role before sharing the operation and replay key.
		c.route.path = strings.TrimPrefix(c.route.path, workbenchRoutePrefix)
		if err := c.authorizePath(); err != nil {
			return err
		}
		if decodeErr != nil {
			stage = "decode"
			return decodeErr
		}
		stage = "transaction"
		status = c.route.status
		if localSessions {
			required := map[string]rule{"request_id": id}
			if c.route.path == localSessionAttachRoute {
				required["session_id"] = func(v any) bool { return id(v) && logicalSession.MatchString(v.(string)) }
			}
			if !shape(c.body, required, nil) {
				return invalid
			}
			return nil
		}
		result, err := c.execute()
		if err == expired {
			rejection = err
			return nil
		}
		if err != nil {
			return err
		}
		c.result = result
		if c.auth["attach_mode"] == cooperative {
			w, err := collabGet(c.tx, workers, str(c.auth, "subject"))
			if err != nil {
				return err
			}
			if w["state"] != "detached" {
				w["last_seen_at"] = c.now
				return collabSave(c.tx, workers, str(w, "worker_id"), w)
			}
		}
		return nil
	})
	if err != nil {
		if err == staleCooperativeCredential {
			w.Header().Set("X-Connie-Credential-Stale", "true")
		}
		return err
	}
	if rejection != nil {
		return rejection
	}
	if localSessions {
		// The Daemon calls the coordination API to register the member.
		// This must happen after releasing the authorization transaction.
		result, code := s.workbenchSessions(r.Context(), c.p["space"], str(c.body, "session_id"))
		switch code {
		case "":
			c.result = result
		case "session_not_found":
			return notFound
		case "binding_conflict":
			return bindingConflict
		default:
			return notReady
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, status, c.result)
		return nil
	}
	if status == 204 {
		w.WriteHeader(status)
		return nil
	}
	if str(c.auth, "role") == "user" {
		if err := c.redactUserResponse(r.Context(), c.result); err != nil {
			return err
		}
	}
	writeJSON(w, status, json.RawMessage(jsonBytes(c.result)))
	return nil
}

func (c *collabCall) matchRequest(r *http.Request) error {
	segments, err := escapedSegments(r.URL.EscapedPath())
	if err != nil {
		return err
	}
	c.route, c.p, err = matchCollab(r.Method, segments[2:])
	return err
}

func (c *collabCall) decodeRequest(r *http.Request) error {
	switch r.Method {
	case "GET":
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return invalid
		}
		if c.route.path == "daemons/:daemon/work" {
			for key, values := range query {
				if len(values) != 1 || (key != "after" && key != "cursor" && key != "limit") {
					return invalid
				}
			}
			if query.Has("cursor") {
				c.workPage = query.Get("cursor")
				if query.Has("after") || c.workPage == "" || len(c.workPage) > 2048 {
					return invalid
				}
			}
			if query.Has("limit") {
				c.workLimit, err = strconv.Atoi(query.Get("limit"))
				if err != nil || c.workLimit < 1 || c.workLimit > 100 {
					return invalid
				}
			}
			if query.Has("after") {
				c.after, err = strconv.ParseInt(query.Get("after"), 10, 64)
				if err != nil || c.after < 0 {
					return invalid
				}
			}
			return nil
		}
		if len(query) != 0 {
			if len(query) != 1 || len(query["after"]) != 1 ||
				!strings.HasSuffix(c.route.path, "/log") && !strings.HasSuffix(c.route.path, "/work") && !strings.HasSuffix(c.route.path, "/inbox") {
				return invalid
			}
			c.after, err = strconv.ParseInt(query.Get("after"), 10, 64)
			if err != nil || c.after < 0 {
				return invalid
			}
		}
	case "POST":
		if !contentType(r, "application/json") || !identity(r) {
			return invalid
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxEnvelope+1))
		if err != nil {
			return invalid
		}
		if len(raw) > maxEnvelope {
			return tooLarge
		}
		c.body, err = collabObject(raw)
		if err != nil || !id(c.body["request_id"]) {
			return invalid
		}
	case "PUT":
		if !contentType(r, "application/octet-stream") || !identity(r) {
			return invalid
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, maxArtifact+1))
		if err != nil {
			return invalid
		}
		if len(data) > maxArtifact {
			return tooLarge
		}
		c.bytes = data
	}
	return nil
}

func (c *collabCall) logRequest(stage string, err error, status int, started time.Time) {
	level, reason, result := slog.LevelInfo, "ok", "accepted"
	if err != nil {
		level, reason, status = logFailure(err)
		result = "rejected"
	} else if status == 409 {
		level, reason, result = slog.LevelWarn, "not_ready", "rejected"
	}
	operation := "authenticate"
	if stage != "authenticate" {
		operation = c.logOperation()
	}
	fields := []any{"operation", operation, "stage", stage, "result", result, "reason", reason,
		"http_status", status, "elapsed_ms", time.Since(started).Milliseconds()}
	for _, pair := range []struct{ label, value string }{
		{"space_id", firstCollabID(c.p["space"], str(c.space, "space_id"), str(c.auth, "space_id"), str(c.result, "space_id"))},
		{"claim_id", firstCollabID(c.p["claim"], str(c.body, "claim_id"), str(c.auth, "claim_id"), str(c.result, "claim_id"))},
		{"spawn_id", firstCollabID(c.p["spawn"], str(c.result, "spawn_id"))}, {"request_id", str(c.body, "request_id")},
		{"daemon_id", firstCollabID(str(c.auth, "daemon_id"), c.p["daemon"])},
	} {
		fields = log.AppendID(fields, pair.label, pair.value)
	}
	c.s.log(level, "collab.request", logLink{}, fields...)
}

func firstCollabID(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (c *collabCall) logOperation() string {
	switch c.route.path {
	case "spaces/:space/cooperative-registrations":
		return "cooperative_register"
	case cooperativeMembershipRoute:
		return "cooperative_status"
	case "spaces/:space/tasks/:task/cooperative-prepare":
		return "cooperative_prepare"
	case "spaces/:space/workers/:worker/claims":
		return "cooperative_claim"
	case workerInboxRoute, workerInboxItemRoute, workerInboxAckRoute:
		return "worker_inbox"
	case routerInboxRoute, routerInboxItemRoute, routerInboxAckRoute:
		return "router_inbox"
	case "claims":
		return "claim"
	case "spawns/:spawn/consume":
		return "consume"
	case "claims/:claim/events":
		switch str(c.body, "kind") {
		case "started", "bound":
			return "start"
		case "stopped", "cancel_ack":
			return "stop"
		case "reconcile", "resumed", "unknown", "failed":
			return "reconcile"
		}
		return "claim_event"
	case "spaces/:space/tasks/:task/cancel":
		return "cancel"
	case "spaces/:space/tasks/:task/reports":
		return "report"
	case "tokens":
		return "issue_token"
	case "approvals/:spawn":
		return "approval"
	case "spaces/:space/spawns":
		return "request_spawn"
	case daemonConnectRoute:
		return "connect"
	case "daemons/:daemon/work":
		return "work"
	case "daemons/:daemon/receipts":
		return "delivery_receipt"
	case "spaces/:space/wake":
		return "wake"
	}
	if c.route.method == "GET" {
		return "read"
	}
	return "write"
}
