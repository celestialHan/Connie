package handler

import (
	"context"
	"net"
	"net/http"
	"strings"

	"connie/internal/server/dal"
	mockhttp "connie/internal/server/handler/mock"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	path := r.URL.EscapedPath()
	if path == "/observe/v1" || strings.HasPrefix(path, "/observe/v1/") {
		s.serveObserver(w, r)
		return
	}
	if path == "/v1/collab" || strings.HasPrefix(path, "/v1/collab/") {
		if err := s.serveCollab(w, r); err != nil {
			httpx.SendError(w, err)
		}
		return
	}
	if (strings.HasPrefix(path, "/fixture/") || strings.HasPrefix(path, "/v1/")) && len(r.CookiesNamed(observerCookie)) != 0 {
		httpx.SendError(w, observerForbidden)
		return
	}
	trace := httpx.Trace{Operation: "http"}
	r = r.WithContext(httpx.WithTrace(r.Context(), &trace))
	var err error
	if s.mockRoutes != nil && mockhttp.Match(path) {
		err = s.mockRoutes.Serve(w, r, &trace)
	} else {
		err = s.serve(w, r, &trace)
	}
	if err != nil {
		level, reason, status := httpx.LogFailure(err)
		fields := []any{"reason", reason, "http_status", status}
		if trace.State != "" {
			fields = append(fields, "execution_state", trace.State)
		}
		httpx.Log(s.logger, level, trace.Operation+".rejected", trace.Link, fields...)
		httpx.SendError(w, err)
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, trace *httpx.Trace) error {
	path := r.URL.EscapedPath()
	if path == "/healthz" {
		trace.Operation = "health"
		if r.Method != "GET" {
			return model.WrongMethod
		}
		if err := s.db.PingContext(r.Context()); err != nil {
			return model.ClassifiedFailure{Err: err, Reason: "sqlite_ping"}
		}
		if err := dal.ProbeArtifacts(s.dir); err != nil {
			return err
		}
		httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
		return nil
	}
	return model.NotFound
}

func (s *Server) ConnContext(ctx context.Context, conn net.Conn) context.Context {
	return mockhttp.ConnContext(ctx, conn)
}
