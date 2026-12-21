package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"

	"connie/internal/protocol"
	"connie/internal/server/handler/agent"
	"connie/internal/server/handler/approval"
	"connie/internal/server/handler/im"
	"connie/internal/server/handler/member"
	"connie/internal/server/handler/message"
	"connie/internal/server/handler/request"
	"connie/internal/server/handler/space"
	"connie/internal/server/handler/task"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"

	"github.com/go-chi/chi/v5"
)

const (
	collabPrefix = "/v1/collab"
	healthPath   = "/healthz"
	sessionPath  = "/workbench/session"
	hostPath     = "/workbench/host.json"
	shutdownPath = "/_connie/shutdown"
)

type ListenerConfig struct {
	CheckHealth func(ctx context.Context) error
	InstanceKey string
	Stop        func()
}

// NewRouter serves only collaboration routes when used without a listener.
func (s *API) NewRouter(listener *ListenerConfig) *chi.Mux {
	router := chi.NewRouter()
	router.Use(routeRequest)
	unknown := s.traced(notFound)
	router.NotFound(unknown)
	router.MethodNotAllowed(unknown)

	router.Route(collabPrefix, func(r chi.Router) {
		r.Use(s.validatePath)
		s.registerShared(r)
		s.registerAgents(r)

		wb := r.Route("/workbench", func(w chi.Router) {
			s.registerShared(w)
			s.registerWorkbench(w)
		})
		s.registerFailures(r, wb)
		s.registerFailures(wb, r)
	})
	if listener == nil {
		return router
	}
	router.HandleFunc(healthPath, s.traced(listener.health))
	if listener.InstanceKey != "" || s.Device != nil {
		router.Post(sessionPath, exactURI(sessionPath, s.serveSession, unknown))
	}
	if listener.InstanceKey != "" {
		router.Get(hostPath, exactURI(hostPath, managedHost, unknown))
		if listener.Stop != nil {
			router.HandleFunc(shutdownPath, exactURI(shutdownPath, listener.shutdown, unknown))
		}
	}
	return router
}

// Each shared operation has one declaration. Workbench requests always use the user role.
func (s *API) registerShared(r chi.Router) {
	r.Post("/spaces", s.requireRole("worker", space.CreateSpace))
	r.Get("/spaces/{space}", s.requireRole("worker router", space.GetSpace))
	r.Post("/spaces/{space}/workers/{worker}/messages", s.requireRole("router", message.SendWorkerMessage))
	r.Get("/spaces/{space}/workers", s.requireRole("router", member.ListWorkers))
	r.Get("/spaces/{space}/log", s.requireRole("router", space.ListEvents))

	r.Get("/approvals", s.requireRole("user", approval.ListApprovals))
	r.Post("/approvals/{spawn}", s.requireRole("user", s.withDevice(approval.ResolveSpawn)))
	r.Get("/spaces/{space}/messages/{message}/images/{image}", s.requireRole("daemon", s.Images.GetMessageImage))
}

func (s *API) registerAgents(r chi.Router) {
	s.registerInbox(r, "/spaces/{space}/inbox", "router")
	s.registerInbox(r, "/spaces/{space}/workers/{worker}/inbox", "worker")

	r.Post("/spaces/{space}/cooperative-registrations", s.requireRole("daemon", member.RegisterSession))
	r.Post("/spaces/{space}/cooperative-membership", s.requireRole("daemon", member.CheckMembership))
	r.Post("/spaces/{space}/tasks/{task}/cooperative-prepare", s.requireRole("daemon", task.PrepareTask))
	r.Post("/spaces/{space}/workers/{worker}/claims", s.requireRole("worker", task.ClaimTask))

	r.Post("/spaces/{space}/attachments", s.requireRole("worker", member.AttachWorker))
	r.Post("/spaces/{space}/workers/{worker}/detach", s.requireRole("worker", member.DetachWorker))
	r.Get("/spaces/{space}/artifacts", s.requireRole("router", task.ListArtifacts))
	r.Post("/spaces/{space}/workers/{worker}/messages/{item}/replies", s.requireRole("daemon worker", message.ReplyToWorkerMessage))
	r.Post("/spaces/{space}/user/messages", s.requireRole("router", message.SendUserMessage))
	r.Post("/spaces/{space}/messages/{item}/replies", s.requireRole("router", message.ReplyToMessage))

	r.Post("/spaces/{space}/tasks", s.requireRole("router", task.CreateTask))
	r.Post("/spaces/{space}/tasks/{task}/steer", s.requireRole("router", task.SteerTask))
	r.Post("/spaces/{space}/tasks/{task}/cancel", s.requireRole("router", task.CancelTask))
	r.Post("/spaces/{space}/tasks/{task}/reports", s.requireRole("worker", task.ReportTask))
	r.Post("/spaces/{space}/tasks/{task}/artifacts", s.requireRole("worker", task.RegisterArtifact))
	r.Put("/spaces/{space}/tasks/{task}/artifacts/{artifact}", s.requireRole("worker", task.UploadArtifact))
	r.Post("/spaces/{space}/decisions", s.requireRole("router", message.RequestDecision))
	r.Post("/spaces/{space}/finish", s.requireRole("router", space.FinishProject))
	r.Post("/spaces/{space}/spawns", s.requireRole("router", member.RequestSpawn))

	r.Post("/daemons/{daemon}/capabilities", s.requireRole("daemon", member.ReportCapabilities))
	r.Get("/daemons/{daemon}/connect", s.connectDaemon)
	r.Get("/daemons/{daemon}/work", s.requireRole("daemon", message.GetEvents))
	r.Post("/daemons/{daemon}/receipts", s.requireRole("daemon", message.SendReceipt))

	r.Post("/claims", s.requireRole("daemon", task.ClaimWork))
	r.Post("/claims/{claim}/events", s.requireRole("daemon", task.ReportClaimEvent))
	r.Post("/spawns/{spawn}/consume", s.requireRole("daemon", member.RedeemSpawn))
	r.Post("/tokens", s.requireRole("daemon", member.IssueToken))
	r.Post("/spaces/{space}/worker-command-approvals", s.requireRole("daemon", approval.RequestCommandApproval))
	r.Post("/spaces/{space}/router/messages", s.requireRole("worker", message.SendRouterMessage))
}

func (s *API) registerWorkbench(r chi.Router) {
	r.Get("/spaces", s.requireRole("user", space.ListSpaces))
	r.Post("/spaces/{space}/delete", s.requireRole("user", space.DeleteSpace))
	r.Post("/spaces/{space}/local-sessions", s.requireRole("user", s.withDevice(member.ListLocalSessions)))
	r.Post("/spaces/{space}/local-sessions/attach", s.requireRole("user", s.withDevice(member.AttachLocalSession)))
	r.Get("/spaces/{space}/tasks", s.requireRole("user", task.ListTasks))
	r.Get("/spaces/{space}/tasks/{task}", s.requireRole("user", task.GetTask))
	r.Post("/spaces/{space}/messages", s.requireRole("user", message.SendMessage))
	r.Post("/spaces/{space}/inbox/{item}/replies", s.requireRole("user", message.ReplyToInboxItem))
	r.Get("/spaces/{space}/spawns/{spawn}", s.requireRole("user", member.GetSpawn))

	r.Post("/spaces/{space}/router/rename", s.requireRole("user", member.RenameRouter))
	r.Post("/spaces/{space}/workers/{worker}/rename", s.requireRole("user", member.RenameWorker))
	r.Post("/spaces/{space}/workers/{worker}/delete", s.requireRole("user", member.DeleteWorker))
	r.Post("/spaces/{space}/spawn-auto-approval/disable", s.requireRole("user", approval.DisableAutoApproval))

	r.Get("/spaces/{space}/router/command-approval", s.requireRole("user", s.withDevice(approval.GetRouterApproval)))
	r.Post("/spaces/{space}/router/command-approval", s.requireRole("user", s.withDevice(approval.DecideRouterApproval)))
	r.Get("/spaces/{space}/im", s.requireRole("user", im.GetSettings))
	r.Post("/spaces/{space}/im", s.requireRole("user", im.UpdateSettings))
	r.Post("/spaces/{space}/rename", s.requireRole("user", space.RenameSpace))
	r.Post("/spaces/{space}/spawn-auto-approval/enable", s.requireRole("user", s.withDevice(approval.EnableAutoApproval)))
}

func (s *API) registerInbox(r chi.Router, path, role string) {
	r.Get(path, s.requireRole(role, message.ListInbox))
	r.Get(path+"/{item}", s.requireRole(role, message.GetInboxItem))
	r.Post(path+"/{item}/ack", s.requireRole(role, message.AcknowledgeInbox))
}

// The service checks the route role against the caller in the operation's transaction.
func (s *API) requireRole(roles string, next request.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		input := s.beginRequest(w, r, roles)
		if input == nil {
			return
		}
		defer s.finishRequest(w, input)
		local, allowed := s.allowRequest(w, r, input)
		if !allowed {
			return
		}
		action := coordination.Action{
			LocalUser:     local,
			Authenticated: func() { s.logRequest(input, "authenticate", nil, http.StatusOK) },
		}
		next(w, r, input, action, s.Execute)
	}
}

func (s *API) withDevice(next func(
	w http.ResponseWriter, r *http.Request, input *model.CollabInput,
	action coordination.Action, execute request.Executor, client agent.Client,
)) request.Handler {
	return func(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
		next(w, r, input, action, execute, s.agentClient())
	}
}

// Authenticate failed matches before disclosing path or method errors.
func (s *API) reject(w http.ResponseWriter, r *http.Request, routeErr error) {
	c := s.beginRequest(w, r, "")
	if c == nil {
		return
	}
	defer s.finishRequest(w, c)
	c.Route = model.Route{}
	c.Params = nil
	local, allowed := s.allowRequest(w, r, c)
	if !allowed {
		return
	}
	c.Trace.Stage, c.Trace.Err = s.Execute(r.Context(), c, coordination.Action{
		LocalUser:     local,
		DecodeErr:     routeErr,
		Authenticated: func() { s.logRequest(c, "authenticate", nil, http.StatusOK) },
	})
}

// Both audiences historically share resource names. Return 404 for a method
// exposed only to the other audience and 405 for an unsupported method.
// Only failed matches need this lookup. Never dispatch to the other router.
func (s *API) registerFailures(r, other chi.Router) {
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		path := chi.RouteContext(req.Context()).RoutePath
		if other.Match(chi.NewRouteContext(), req.Method, path) {
			s.reject(w, req, model.NotFound)
			return
		}
		s.reject(w, req, model.WrongMethod)
	})
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		path := chi.RouteContext(req.Context()).RoutePath
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
			if other.Match(chi.NewRouteContext(), method, path) {
				if method == req.Method || other.Match(chi.NewRouteContext(), req.Method, path) {
					break
				}
				s.reject(w, req, model.WrongMethod)
				return
			}
		}
		s.reject(w, req, model.NotFound)
	})
}

// The wire command and replay keys predate Chi. Convert the matched template,
// never a user-supplied URL or parameter, to the persisted :name spelling.
var commandParams = strings.NewReplacer("{", ":", "}", "")

func commandID(pattern string) string {
	return commandParams.Replace(strings.TrimPrefix(pattern, collabPrefix+"/"))
}

func routeRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := chi.RouteContext(r.Context())
		route.RoutePath = r.URL.EscapedPath()
		switch r.Method {
		case http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions,
			http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace, "QUERY":
		default:
			// Let handlers apply their existing method and authentication rules
			// to extension methods, preserving the original request method.
			route.RouteMethod = http.MethodOptions
		}
		next.ServeHTTP(w, r)
	})
}

// Normalize each segment separately so encoded slashes stay inside IDs.
func (s *API) validatePath(next http.Handler) http.Handler {
	return noStore(func(w http.ResponseWriter, req *http.Request) {
		path := strings.TrimPrefix(req.URL.EscapedPath(), collabPrefix)
		if path == "" {
			s.reject(w, req, model.NotFound)
			return
		}
		segments, err := escapedSegments(path)
		if err != nil {
			s.reject(w, req, err)
			return
		}
		for i, part := range segments {
			segments[i] = url.PathEscape(part)
		}
		chi.RouteContext(req.Context()).RoutePath = "/" + strings.Join(segments, "/")
		next.ServeHTTP(w, req)
	})
}

func pathParams(req *http.Request) map[string]string {
	values := chi.RouteContext(req.Context()).URLParams
	params := make(map[string]string, len(values.Keys))
	for i, key := range values.Keys {
		if key != "*" && key != "" {
			params[key], _ = url.PathUnescape(values.Values[i])
		}
	}
	return params
}

func notFound(w http.ResponseWriter, r *http.Request, trace *model.RequestTrace) error {
	return model.NotFound
}

func escapedSegments(path string) ([]string, error) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, p := range parts {
		if p == "." || p == ".." {
			return nil, model.Invalid
		}
		v, err := url.PathUnescape(p)
		if err != nil || !protocol.ValidID(v) {
			return nil, model.Invalid
		}
		parts[i] = v
	}
	return parts, nil
}

func exactURI(uri string, next, fallback http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != uri {
			fallback(w, r)
			return
		}
		next(w, r)
	}
}

func (cfg ListenerConfig) shutdown(w http.ResponseWriter, r *http.Request) {
	challenge := r.Header.Get("X-Connie-Challenge")
	mac := hmac.New(sha256.New, []byte(cfg.InstanceKey))
	_, _ = mac.Write([]byte("stop:" + challenge))
	proof, _ := hex.DecodeString(r.Header.Get("X-Connie-Shutdown"))
	if r.Method != http.MethodPost || !protocol.ValidHash(challenge) || !hmac.Equal(mac.Sum(nil), proof) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	mac.Reset()
	_, _ = mac.Write([]byte("stopping:" + challenge))
	w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
	w.WriteHeader(http.StatusAccepted)
	cfg.Stop()
}

func managedHost(w http.ResponseWriter, r *http.Request) {
	mode := os.Getenv("CONNIE_HOST_MODE")
	if mode != "mock" && mode != "real" {
		mode = "unknown"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"host_mode": mode})
}

func (cfg ListenerConfig) health(w http.ResponseWriter, r *http.Request, trace *model.RequestTrace) error {
	trace.Operation = "health"
	if r.Method != http.MethodGet {
		return model.WrongMethod
	}
	// Prove ownership even when the health check itself fails.
	challenge := r.Header.Get("X-Connie-Challenge")
	if cfg.InstanceKey != "" && r.URL.RequestURI() == healthPath && protocol.ValidHash(challenge) {
		mac := hmac.New(sha256.New, []byte(cfg.InstanceKey))
		_, _ = mac.Write([]byte(challenge))
		w.Header().Set("X-Connie-Instance", hex.EncodeToString(mac.Sum(nil)))
	}
	if cfg.CheckHealth == nil {
		return model.Unavailable
	}
	if err := cfg.CheckHealth(r.Context()); err != nil {
		return err
	}
	request.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func (s *API) serveSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isLoopback(r) || !originAllowed(r) || !request.ContentType(r, "application/json") || len(r.Header.Values("Authorization")) > 0 {
		http.Error(w, "forbidden", 403)
		return
	}
	result, status := s.agentClient().HandleSession(w, r)
	if status == http.StatusBadRequest && result == nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	request.WriteJSON(w, status, result)
}
