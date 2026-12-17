package handler

import (
	"context"
	"net"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	mockhttp "connie/internal/server/handler/mock"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.routerOnce.Do(func() { s.router = s.HTTPRouter("", nil) })
	s.router.ServeHTTP(w, r)
}

// HTTPRouter builds the API and lifecycle routes. Callers may register static
// assets on the returned mux before serving requests.
func (s *Server) HTTPRouter(key string, stop func()) *chi.Mux {
	router := chi.NewRouter()
	router.Use(routeRequest)
	unknown := s.traced(func(w http.ResponseWriter, r *http.Request, trace *httpx.Trace) error {
		return model.NotFound
	})
	isolatedUnknown := isolateObserver(unknown)
	notFound := func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if strings.HasPrefix(path, "/fixture/") || strings.HasPrefix(path, "/v1/") {
			isolatedUnknown(w, r)
			return
		}
		unknown(w, r)
	}
	router.NotFound(notFound)
	router.MethodNotAllowed(notFound)

	for _, path := range []string{"/observe/v1", "/observe/v1/*"} {
		router.HandleFunc(path, noStore(s.serveObserver))
	}
	for _, path := range []string{"/v1/collab", "/v1/collab/*"} {
		router.HandleFunc(path, noStore(s.handleCollab))
	}
	router.HandleFunc("/healthz", managedHealth(s.traced(s.health), key))
	if key != "" {
		router.Post("/workbench/session", exactURI("/workbench/session", s.login, notFound))
		router.Get("/workbench/host.json", exactURI("/workbench/host.json", managedHost, notFound))
		if stop != nil {
			router.HandleFunc("/_connie/shutdown", exactURI("/_connie/shutdown", managedShutdown(key, stop), notFound))
		}
	}
	if s.mockRoutes != nil {
		serveMock := isolateObserver(s.traced(s.mockRoutes.Serve))
		for _, path := range []string{"/fixture/feishu", "/fixture/tasks/*", "/v1/poll", "/v1/events", "/v1/artifacts/*"} {
			router.HandleFunc(path, serveMock)
		}
	}
	return router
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

func noStore(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

func isolateObserver(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(r.CookiesNamed(observerCookie)) != 0 {
			w.Header().Set("Cache-Control", "no-store")
			httpx.SendError(w, observerForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) handleCollab(w http.ResponseWriter, r *http.Request) {
	if err := s.serveCollab(w, r); err != nil {
		httpx.SendError(w, err)
	}
}

func (s *Server) traced(serve func(w http.ResponseWriter, r *http.Request, trace *httpx.Trace) error) http.HandlerFunc {
	return noStore(func(w http.ResponseWriter, r *http.Request) {
		trace := httpx.Trace{Operation: "http"}
		r = r.WithContext(httpx.WithTrace(r.Context(), &trace))
		if err := serve(w, r, &trace); err != nil {
			level, reason, status := httpx.LogFailure(err)
			fields := []any{"reason", reason, "http_status", status}
			if trace.State != "" {
				fields = append(fields, "execution_state", trace.State)
			}
			httpx.Log(s.logger, level, trace.Operation+".rejected", trace.Link, fields...)
			httpx.SendError(w, err)
		}
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request, trace *httpx.Trace) error {
	trace.Operation = "health"
	if r.Method != http.MethodGet {
		return model.WrongMethod
	}
	if err := s.db.PingContext(r.Context()); err != nil {
		return model.ClassifiedFailure{Err: err, Reason: "sqlite_ping"}
	}
	if err := s.probeStorage(); err != nil {
		return err
	}
	httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
	return nil
}

func (s *Server) ConnContext(ctx context.Context, conn net.Conn) context.Context {
	return mockhttp.ConnContext(ctx, conn)
}
