package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"connie/internal/pkg/slogx"
	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/handler/member"
	"connie/internal/server/handler/space"
	"connie/internal/server/handler/task"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	"connie/internal/server/service"
)

type collaboration interface {
	Begin(tx *sql.Tx, now int64)
	Authenticate() error
	AuthorizePath() error
	Execute() (model.Object, error)
	RedactUserResponse(ctx context.Context, result model.Object) error
	RefreshWorkerPresence() error
}

type collabCall struct {
	*model.CollabInput
	collaboration
	s *Server
}

func (s *Server) newCollabRequest(input *model.CollabInput) *service.Request {
	request := service.NewRequest(input, s.config.collab, s.serverEpoch, collabRoutes, func(id string) (string, string) {
		return s.collabHub.activity(id, s.now)
	}, s.db.QueryContext)
	request.IMProjects = s.imProjects
	return request
}

func (s *Server) serveCollab(w http.ResponseWriter, r *http.Request) (outErr error) {
	w.Header().Set("X-Connie-Server-Epoch", s.serverEpoch)
	started := time.Now()
	input := &model.CollabInput{Secret: httpx.BearerToken(r)}
	request := s.newCollabRequest(input)
	c := collabCall{s: s, CollabInput: input, collaboration: request}
	stage := "authenticate"
	var status int
	defer func() {
		if stage != "upgrade" || outErr != nil {
			c.logRequest(stage, outErr, status, started)
		}
	}()
	routeErr := c.matchRequest(r)
	if c.Route.Path == model.DaemonConnectRoute {
		stage = "upgrade"
	}
	if len(r.CookiesNamed(observerCookie)) != 0 {
		return model.Forbidden
	}
	if stage == "upgrade" {
		return c.connectDaemon(w, r, started)
	}
	workbench := strings.HasPrefix(c.Route.Path, model.WorkbenchRoutePrefix)
	_, hasAuthorization := r.Header["Authorization"]
	localUser := workbench && !hasAuthorization && space.IsLoopbackWorkbench(r)
	if workbench && s.workbenchLogin != nil {
		if !localUser {
			return model.Forbidden
		}
		if code := s.checkLogin(w, r); code != http.StatusOK {
			status = code
			return nil
		}
	}
	commandApproval := c.Route.Path == model.WorkbenchRouterApprovalRoute
	if commandApproval && (!localUser || s.workbenchRouterApproval == nil) {
		return model.Forbidden
	}
	localSessions := c.Route.Path == model.WorkbenchRoutePrefix+model.LocalSessionsRoute || c.Route.Path == model.WorkbenchRoutePrefix+model.LocalSessionAttachRoute
	if localSessions && (!localUser || s.workbenchSessions == nil) {
		return model.Forbidden
	}
	if c.Secret == "" && !localUser {
		return model.Forbidden
	}
	if workbench && r.Method == http.MethodPost && !space.WorkbenchOriginAllowed(r) {
		return model.Forbidden
	}
	decodeErr := routeErr
	if decodeErr == nil {
		decodeErr = c.decodeRequest(r)
		if decodeErr == nil && r.Method == http.MethodPost {
			if code, err := c.authorizeSpawn(w, r, localUser); code != 0 || err != nil {
				stage, status = "authorize", code
				return err
			}
		}
	}
	keepImages := false
	if decodeErr == nil && len(c.MessageImages) != 0 {
		defer func() {
			if !keepImages {
				for _, image := range c.MessageImages {
					if image.StorageKey != "" {
						if err := s.messageAttachments.Remove(image.StorageKey); err != nil {
							httpx.Log(s.logger, slog.LevelError, "message_attachment.cleanup_failed", httpx.Link{})
						}
					}
				}
			}
		}()
		stage = "stage_images"
		for i := range c.MessageImages {
			image := &c.MessageImages[i]
			key, err := s.messageAttachments.Stage(*image)
			if err != nil {
				return err
			}
			image.StorageKey, image.Bytes = key, nil
		}
		stage = "authenticate"
	}
	var rejection error
	err := s.transact(r.Context(), func(tx *sql.Tx) error {
		c.Begin(tx, s.now().UnixMilli())
		if localUser {
			c.Auth = Object{"role": "user", "subject": "local-user"}
		} else if err := c.Authenticate(); err != nil {
			return err
		}
		c.logRequest("authenticate", nil, 200, started)
		stage = "authorize"
		if c.Route.Path == "" {
			return decodeErr
		}
		if !strings.Contains(" "+c.Route.Roles+" ", " "+wirejson.Str(c.Auth, "role")+" ") {
			return model.Forbidden
		}
		// The matched route enforces its role before sharing the operation and replay key.
		c.Route.Path = strings.TrimPrefix(c.Route.Path, model.WorkbenchRoutePrefix)
		if err := c.AuthorizePath(); err != nil {
			return err
		}
		if decodeErr != nil {
			stage = "decode"
			return decodeErr
		}
		stage = "transaction"
		status = c.Route.Status
		if commandApproval {
			if r.Method == http.MethodPost {
				required := map[string]wirejson.Rule{
					"request_id": wirejson.ID,
					"id":         wirejson.ID,
					"action": func(v any) bool {
						switch v {
						case "approve", "approve_session", "reject", "revoke_session":
							return true
						default:
							return false
						}
					},
				}
				if !wirejson.Shape(c.Body, required, map[string]wirejson.Rule{"proof": approvalProof}) {
					return model.Invalid
				}
			}
			return nil
		}
		if localSessions {
			required := map[string]wirejson.Rule{"request_id": wirejson.ID}
			if c.Route.Path == model.LocalSessionAttachRoute {
				required["session_id"] = func(v any) bool { return wirejson.ID(v) && service.ValidLogicalSession(v.(string)) }
			}
			if !wirejson.Shape(c.Body, required, nil) {
				return model.Invalid
			}
			return nil
		}
		result, err := c.Execute()
		if err == expired {
			rejection = err
			return nil
		}
		if err != nil {
			return err
		}
		c.Result = result
		if err := c.RefreshWorkerPresence(); err != nil {
			return err
		}
		if c.MessageImagesReferenced {
			if err := r.Context().Err(); err != nil {
				return err
			}
		}
		// The callback succeeded. A commit error may still leave these references durable.
		keepImages = c.MessageImagesReferenced
		return nil
	})
	if err != nil {
		if keepImages && (errors.Is(err, sql.ErrTxDone) || dal.CommitRejected(err)) {
			keepImages = false
		}
		if err == service.StaleCooperativeCredential {
			w.Header().Set("X-Connie-Credential-Stale", "true")
		}
		return err
	}
	if rejection != nil {
		return rejection
	}
	if commandApproval {
		body := c.Body
		if r.Method == http.MethodGet {
			body = Object{"action": "status"}
		}
		if s.workbenchLogin != nil && r.Method == http.MethodPost {
			body["proof"] = Object{"session": workbenchSession(r)}
		}
		result, responseStatus := s.workbenchRouterApproval(r.Context(), c.Params["space"], body)
		status = responseStatus
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, status, result)
		return nil
	}
	if localSessions {
		// The Daemon calls the coordination API to register the member.
		// This must happen after releasing the authorization transaction.
		result, code := s.workbenchSessions(r.Context(), c.Params["space"], wirejson.Str(c.Body, "session_id"))
		switch code {
		case "":
			c.Result = result
		case "session_not_found":
			return model.NotFound
		case "binding_conflict":
			return service.BindingConflict
		default:
			return model.NotReady
		}
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, status, c.Result)
		return nil
	}
	if c.Route.Path == model.MessageImageRoute {
		file, err := s.messageAttachments.OpenVerified(c.MessageImage)
		if err != nil {
			return err
		}
		defer file.Close()
		return space.WriteMessageImage(w, status, wirejson.Str(c.MessageImage.Metadata, "media_type"),
			wirejson.Num(c.MessageImage.Metadata, "size"), file)
	}
	if status == 204 {
		w.WriteHeader(status)
		return nil
	}
	if wirejson.Str(c.Auth, "role") == "user" {
		if err := c.RedactUserResponse(r.Context(), c.Result); err != nil {
			return err
		}
	}
	httpx.WriteJSON(w, status, json.RawMessage(wirejson.JSONBytes(c.Result)))
	return nil
}

func (c *collabCall) matchRequest(r *http.Request) error {
	segments, err := httpx.EscapedSegments(r.URL.EscapedPath())
	if err != nil {
		return err
	}
	c.Route, c.Params, err = matchCollab(r.Method, segments[2:])
	return err
}

func (c *collabCall) decodeRequest(r *http.Request) error {
	switch r.Method {
	case "GET":
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return model.Invalid
		}
		if c.Route.Path == "daemons/:daemon/work" {
			c.After, c.WorkPage, c.WorkLimit, err = member.WorkQuery(query)
			return err
		}
		if strings.HasSuffix(c.Route.Path, "/log") && query.Has("limit") {
			if len(query["limit"]) != 1 {
				return model.Invalid
			}
			c.LogLimit, err = strconv.Atoi(query.Get("limit"))
			if err != nil || c.LogLimit < 1 || c.LogLimit > 100 {
				return model.Invalid
			}
			query.Del("limit")
		}
		if len(query) != 0 {
			if len(query) != 1 || len(query["after"]) != 1 ||
				!strings.HasSuffix(c.Route.Path, "/log") && !strings.HasSuffix(c.Route.Path, "/work") && !strings.HasSuffix(c.Route.Path, "/inbox") {
				return model.Invalid
			}
			c.After, err = strconv.ParseInt(query.Get("after"), 10, 64)
			if err != nil || c.After < 0 {
				return model.Invalid
			}
		}
	case "POST":
		if strings.TrimPrefix(c.Route.Path, model.WorkbenchRoutePrefix) == model.MessageRoute && httpx.ContentType(r, "multipart/form-data") {
			return space.DecodeMessageMultipart(r, c.CollabInput)
		}
		if !httpx.ContentType(r, "application/json") || !httpx.IdentityEncoding(r) {
			return model.Invalid
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, model.MaxEnvelope+1))
		if err != nil {
			return model.Invalid
		}
		if len(raw) > model.MaxEnvelope {
			return model.TooLarge
		}
		decoded, err := wirejson.Decode(raw)
		c.Body, _ = decoded.(Object)
		if err != nil || !wirejson.ID(c.Body["request_id"]) {
			return model.Invalid
		}
	case "PUT":
		data, err := task.ReadArtifact(r)
		c.ArtifactBytes = data
		return err
	}
	return nil
}

func (c *collabCall) logRequest(stage string, err error, status int, started time.Time) {
	level, reason, result := slog.LevelInfo, "ok", "accepted"
	if err != nil {
		level, reason, status = httpx.LogFailure(err)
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
		case http.StatusPreconditionRequired:
			reason, result = "passkey_required", "challenge"
		}
	}
	operation := "authenticate"
	if stage != "authenticate" {
		operation = c.logOperation()
	}
	fields := []any{"operation", operation, "stage", stage, "result", result, "reason", reason,
		"http_status", status, "elapsed_ms", time.Since(started).Milliseconds()}
	for _, pair := range []struct{ label, value string }{
		{"space_id", firstCollabID(c.Params["space"], wirejson.Str(c.Space, "space_id"), wirejson.Str(c.Auth, "space_id"), wirejson.Str(c.Result, "space_id"))},
		{"claim_id", firstCollabID(c.Params["claim"], wirejson.Str(c.Body, "claim_id"), wirejson.Str(c.Auth, "claim_id"), wirejson.Str(c.Result, "claim_id"))},
		{"spawn_id", firstCollabID(c.Params["spawn"], wirejson.Str(c.Result, "spawn_id"))}, {"request_id", wirejson.Str(c.Body, "request_id")},
		{"daemon_id", firstCollabID(wirejson.Str(c.Auth, "daemon_id"), c.Params["daemon"])},
	} {
		fields = slogx.AppendID(fields, pair.label, pair.value)
	}
	httpx.Log(c.s.logger, level, "collab.request", httpx.Link{}, fields...)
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
	switch c.Route.Path {
	case "spaces/:space/cooperative-registrations":
		return "cooperative_register"
	case model.CooperativeMembershipRoute:
		return "cooperative_status"
	case "spaces/:space/tasks/:task/cooperative-prepare":
		return "cooperative_prepare"
	case "spaces/:space/workers/:worker/claims":
		return "cooperative_claim"
	case model.WorkerInboxRoute, model.WorkerInboxItemRoute, model.WorkerInboxAckRoute:
		return "worker_inbox"
	case model.RouterInboxRoute, model.RouterInboxItemRoute, model.RouterInboxAckRoute:
		return "router_inbox"
	case model.WorkerCommandApprovalRoute:
		return "worker_command_approval_notice"
	case "claims":
		return "claim"
	case "spawns/:spawn/consume":
		return "consume"
	case "claims/:claim/events":
		switch wirejson.Str(c.Body, "kind") {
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
	case model.DaemonConnectRoute:
		return "connect"
	case "daemons/:daemon/work":
		return "work"
	case "daemons/:daemon/receipts":
		return "delivery_receipt"
	case "spaces/:space/wake":
		return "wake"
	}
	if c.Route.Method == "GET" {
		return "read"
	}
	return "write"
}

func approvalProof(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"challenge": wirejson.ID, "credential": func(x any) bool { _, ok := x.(Object); return ok }}, nil)
}

// Verify managed spawn grants before entering the SQLite transaction. The normal
// transaction still checks ownership, binding hash, expiry and idempotency.
// No assertion or challenge is included in the replay record.
func (c *collabCall) authorizeSpawn(w http.ResponseWriter, r *http.Request, localUser bool) (int, error) {
	spaceID := c.Params["space"]
	op := Object{"request_id": c.Body["request_id"]}
	switch strings.TrimPrefix(c.Route.Path, model.WorkbenchRoutePrefix) {
	case "approvals/:spawn":
		if c.Body["decision"] != "approve" {
			return 0, nil
		}
		op["action"] = "spawn"
		if c.Body["auto_approve_spawn"] == true {
			op["action"] = "spawn_remember"
		}
		// The canonical binding hash includes the project, Worker, cwd and deadline.
		op["id"], op["binding_hash"] = c.Params["spawn"], c.Body["binding_hash"]
	case model.EnableSpawnAutoApprovalRoute:
		op["action"], op["id"] = "enable_spawn", spaceID
	default:
		return 0, nil
	}
	if c.s.workbenchRouterApproval == nil {
		if localUser {
			return 0, model.Forbidden
		}
		return 0, nil // Independently deployed Server uses explicit user credentials.
	}
	if !localUser {
		return 0, model.Forbidden
	}
	if proof, ok := c.Body["proof"]; ok {
		if !approvalProof(proof) {
			return 0, model.Invalid
		}
		op["proof"] = proof
		delete(c.Body, "proof")
	}
	if c.s.workbenchLogin != nil {
		op["proof"] = Object{"session": workbenchSession(r)}
	}
	result, status := c.s.workbenchRouterApproval(r.Context(), spaceID, op)
	if status == http.StatusOK {
		if result["state"] != "verified" || op["proof"] == nil {
			return 0, model.Forbidden
		}
		c.SpawnVerified = true
		return 0, nil
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, status, result)
	return status, nil
}
