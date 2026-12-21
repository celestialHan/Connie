package daemontest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team"
	"connie/internal/serverapi"
)

type busyRouterHost struct {
	*recoveryWorker
	busy       bool
	deliveries []model.Evidence
}

func (h *busyRouterHost) DeferReminder(spec model.Spec) bool {
	return h.busy || h.recoveryWorker.DeferReminder(spec)
}

func (h *busyRouterHost) Input(ctx context.Context, spec model.Spec, text string, images ...runtime.Image) (model.Evidence, error) {
	if spec.ReplyMessageID != "" {
		spec.Text = text
		h.deliveries = append(h.deliveries, model.Evidence{Spec: spec})
		h.busy = true
	}
	return h.recoveryWorker.Input(ctx, spec, text, images...)
}

func TestIntegrationRouterReadsBatchAfterIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &busyRouterHost{}
		f, _, _, space := newWorkerWithHost(t, func(worker *recoveryWorker) team.Host {
			host.recoveryWorker = worker
			return host
		})
		d, ctx := f.Daemon, t.Context()
		current, _, err := d.Store.GetExecution(store.Router, space)
		if err != nil {
			t.Fatal(err)
		}
		token, err := d.Role(ctx, object{"role": "router", "space_id": space, "claim_id": current.Claim})
		if err != nil {
			t.Fatal(err)
		}
		base := serverapi.Route("spaces", space)
		host.busy = true
		var ids []string
		for _, text := range []string{"first", "second", "third"} {
			m := f.Post("user-test", serverapi.Route("workbench", "spaces", space, "messages"), text, object{"text": text})
			ids = append(ids, m["message_id"].(string))
		}
		flush := func() {
			t.Helper()
			if err := d.notify(ctx); err != nil {
				t.Fatal(err)
			}
		}
		flush()
		if len(host.deliveries) != 0 {
			t.Fatal("interrupted busy Router")
		}
		host.busy = false
		flush()
		if len(host.deliveries) != 1 || host.deliveries[0].ReplyMessageID != ids[0] ||
			!strings.Contains(host.deliveries[0].Text, "3 unread. Read with connie inbox.") {
			t.Fatalf("expected one batch reminder: %+v", host.deliveries)
		}
		var page struct {
			Items []struct {
				Data struct {
					ID string `json:"work_id"`
				}
			}
		}
		if err := d.AsRole(ctx, token, http.MethodGet, base+"/inbox?view=unread", "", nil, &page); err != nil || len(page.Items) != 3 {
			t.Fatal("unread page", err, page)
		}
		for i, entry := range page.Items {
			if entry.Data.ID != ids[i] {
				t.Fatal("wrong cursor order", page)
			}
		}
		f.Post(token, base+"/inbox/"+ids[0]+"/ack", "page", object{"additional_items": ids[1:]})
		flush()
		if len(host.deliveries) != 1 {
			t.Fatal("read triggered another turn before idle")
		}
		f.Post(token, base+"/messages/"+ids[1]+"/replies", "answer-second", object{"text": "answered"})
		host.busy = false
		flush()
		if len(host.deliveries) != 2 || host.deliveries[1].ReplyMessageID != ids[2] ||
			!strings.Contains(host.deliveries[1].Text, "connie inbox --item "+ids[2]+".") {
			t.Fatalf("lost unanswered message or replayed a reply: %+v", host.deliveries)
		}
	})
}

func TestIntegrationRouterWriteback(t *testing.T) { synctest.Test(t, checkRouterWriteback) }

func checkRouterWriteback(t *testing.T) {
	testHost := &recordingHost{}
	f := newProject(t, testHost.wrap)
	d := f.Daemon
	app := f.API
	userToken := "user-test"
	out, err := d.Team.StartProject(t.Context(), model.Registration{
		SessionRef: model.SessionRef{Origin: d.HTTP.Origin(), Session: "cs_review"},
		CWD:        d.Workspace, Name: "Review", RequestID: "review-create",
	}, "Router replies")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, found, err := d.Store.GetExecution(store.Router, out.Space)
	if err != nil || !found || current.State != "running" {
		t.Fatalf("Router unavailable: %v, %v", current, err)
	}
	routerToken, err := d.Role(t.Context(), object{"role": "router", "space_id": current.Space, "claim_id": current.Claim})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	original := d.HTTP
	defer func() { d.HTTP = original }()

	for _, mode := range []string{"retry", "cli-first", "race", "oversize-retry", "oversize-conflict"} {
		var message struct {
			ID string `json:"message_id"`
		}
		if err := d.AsRole(ctx, userToken, http.MethodPost, serverapi.Route("workbench", "spaces", current.Space, "messages"), "message-"+mode, object{"text": "ask " + mode}, &message); err != nil {
			t.Fatal(err)
		}
		if err := d.notify(ctx); err != nil {
			t.Fatal(err)
		}
		if testHost.Spec.ReplyMessageID != message.ID || !strings.Contains(testHost.Text, "item="+message.ID+" from=user") ||
			strings.Contains(testHost.Text, "ask "+mode) || !strings.Contains(testHost.Text, "connie inbox.") ||
			!strings.HasPrefix(testHost.Text, expectedCollaborationHeader(current.Space)) ||
			strings.Contains(testHost.Text, blanketAuthorization) ||
			!strings.Contains(testHost.Text, "Connie will put it in the original conversation") {
			t.Fatalf("incorrect PMO reminder: %+v, %q", testHost.Spec, testHost.Text)
		}
		var entry object
		inboxPath := serverapi.Route("spaces", current.Space, "inbox", message.ID)
		if err := d.AsRole(ctx, routerToken, http.MethodGet, inboxPath, "", nil, &entry); err != nil {
			t.Fatal(err)
		}
		if data, ok := entry["data"].(map[string]any); !ok || data["text"] != "ask "+mode {
			t.Fatalf("missing PMO message from Router inbox: %v", entry)
		}
		f.Post(routerToken, inboxPath+"/ack", "inbox:"+message.ID, object{})
		reply := model.RouterReply{Space: current.Space, Claim: current.Claim, Session: current.Session, Thread: "thread", Turn: "turn", MessageID: message.ID, Text: "automatic answer"}
		path := serverapi.Route("spaces", current.Space, "messages", message.ID, "replies")
		sendCLIReply := func() {
			t.Helper()
			if err := d.AsRole(ctx, routerToken, http.MethodPost, path, "cli-"+mode, object{"text": "explicit answer"}, nil); err != nil {
				t.Error(err)
			}
		}
		if mode == "cli-first" || mode == "oversize-conflict" {
			sendCLIReply()
		}
		var requestIDs []string
		d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(mode, "oversize-") && r.Method == http.MethodGet &&
				r.URL.Path == serverapi.Route("spaces", current.Space, "log") {
				_, _ = io.WriteString(w, `{"items":[],"padding":"`+strings.Repeat("x", auth.DetailLimit)+`"}`)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == path {
				var body object
				raw, err := io.ReadAll(r.Body)
				if err != nil || json.Unmarshal(raw, &body) != nil {
					t.Error("cannot decode reply request")
					w.WriteHeader(400)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				requestIDs = append(requestIDs, body["request_id"].(string))
				if body["text"] != "automatic answer" {
					t.Error("pending reply was overwritten")
				}
				if (mode == "retry" || mode == "oversize-retry") && len(requestIDs) == 1 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(503)
					return
				}
				if mode == "race" {
					if err := (&auth.Client{HTTP: original}).AsRole(ctx, routerToken, http.MethodPost, path, "racing-cli", object{"text": "explicit answer"}, nil); err != nil {
						t.Error(err)
					}
				}
			}
			app.ServeHTTP(w, r)
		}))
		d.hooks.replies.RecordReply(reply)
		reply.Text = "must not overwrite"
		d.hooks.replies.RecordReply(reply)
		synctest.Wait()
		// Check the persisted retry state independently of the Router implementation.
		key := "router-reply:" + message.ID
		var stored struct {
			State    string `json:"state"`
			Attempts int    `json:"attempts"`
			Next     int64  `json:"next_attempt_at"`
		}
		checkState := func(state string) {
			t.Helper()
			err := d.Store.Transaction(func(tx *store.Tx) error {
				found, err := tx.Get(store.Host, key, &stored)
				if err == nil && !found {
					return errors.New("pending record missing")
				}
				return err
			})
			if err != nil || stored.State != state {
				t.Fatalf("%s: record state=%q, err=%v", mode, stored.State, err)
			}
		}
		text, state, posts := "explicit answer", "skipped", 0
		switch mode {
		case "retry", "oversize-retry":
			checkState("pending")
			if stored.Attempts != 1 || stored.Next <= time.Now().Add(time.Second).UnixMilli() {
				t.Fatalf("retry not scheduled: %+v", stored)
			}
			time.Sleep(time.Until(time.UnixMilli(stored.Next)))
			synctest.Wait()
			text, state, posts = "automatic answer", "sent", 2
		case "race", "oversize-conflict":
			posts = 1
		}
		checkState(state)
		if len(requestIDs) != posts {
			t.Fatalf("%s: got %d POSTs, want %d", mode, len(requestIDs), posts)
		}
		for _, id := range requestIDs {
			if id != auth.Digest([]byte("router-auto-reply:"+current.Space+":"+message.ID)) {
				t.Fatalf("%s: unstable request ID", mode)
			}
		}
		d.HTTP = original
		var log struct {
			Items []struct {
				Kind string
				Data object
			}
		}
		if err := d.AsRole(ctx, routerToken, http.MethodGet, serverapi.Route("spaces", current.Space, "log"), "", nil, &log); err != nil {
			t.Fatal(err)
		}
		var count int
		for _, event := range log.Items {
			if event.Kind == "reply" && event.Data["item_id"] == message.ID {
				count++
				if event.Data["text"] != text {
					t.Fatal(event.Data)
				}
			}
		}
		if count != 1 {
			t.Fatalf("%s: %d replies", mode, count)
		}
	}
}
