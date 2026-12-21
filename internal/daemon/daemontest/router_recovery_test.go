package daemontest

import (
	"errors"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

func TestIntegrationRouterCapacityAfterFinish(t *testing.T) {
	synctest.Test(t, checkRouterCapacityAfterFinish)
}

func checkRouterCapacityAfterFinish(t *testing.T) {
	f := newProject(t, nil)
	d := f.Daemon
	for n := 1; n <= 4; n++ {
		sessionID := "cs_router_" + strconv.Itoa(n)
		out, err := d.Team.StartProject(t.Context(), model.Registration{
			SessionRef: model.SessionRef{Origin: d.HTTP.Origin(), Session: sessionID},
			CWD:        d.Workspace, Name: "Router test", RequestID: sessionID + ":start",
		}, "finish sequential spaces")
		if err != nil {
			t.Fatal(err)
		}
		space := out.Space
		if err = d.notify(t.Context()); err != nil {
			t.Fatal(err)
		}
		r, found, err := d.Store.GetExecution(store.Router, space)
		if err != nil || !found || r.State != "running" {
			t.Fatalf("wake %d: found=%v row=%+v err=%v", n, found, r, err)
		}
		if n == 4 {
			break
		}
		proof, err := d.Host.Inspect(t.Context(), r.Claim)
		if err != nil {
			t.Fatal(err)
		}
		if n == 2 {
			// Lose the CLI reply and reconnect after a Server restart.
			token, err := d.Role(t.Context(), object{"role": "router", "space_id": space, "claim_id": r.Claim})
			if err != nil {
				t.Fatal(err)
			}
			f.Post(token, serverapi.Route("spaces", space, "finish"), sessionID+":finish", object{"summary": "done"})
			f.restartServer()
		} else {
			d.routerPost(t, proof.Spec, "finish", sessionID+":finish", object{"summary": "done"})
			if before, _, err := d.Store.GetExecution(store.Router, space); err != nil || before.State != "running" {
				t.Fatalf("CLI response retired the Router: %+v, %v", before, err)
			}
		}
		if n == 1 {
			// Deliver the committed range as a push, without a claim inventory.
			after, err := d.Inbox.GetCheckpoint()
			if err != nil {
				t.Fatal(err)
			}
			var page model.EventBatch
			if err := d.Request(t.Context(), http.MethodGet, d.Path()+"/work?after="+strconv.FormatInt(after, 10), nil, auth.DetailLimit, &page); err != nil {
				t.Fatal(err)
			}
			page.After, page.Claims = &after, nil
			if err := d.Dispatcher.DispatchEvents(t.Context(), page); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		} else if err := d.notify(t.Context()); err != nil {
			t.Fatal(err)
		}
		r, _, err = d.Store.GetExecution(store.Router, space)
		if err != nil || r.State != "completed" {
			t.Fatalf("finish %d: %+v, %v", n, r, err)
		}
		if _, err = d.Host.Inspect(t.Context(), r.Claim); !errors.Is(err, runtime.ErrUnavailable) {
			t.Fatalf("finished Router still live: %v", err)
		}
	}
}

func TestIntegrationRouterAbsenceUnderDifferentControllerGrant(t *testing.T) {
	synctest.Test(t, checkRouterAbsenceUnderDifferentControllerGrant)
}

func checkRouterAbsenceUnderDifferentControllerGrant(t *testing.T) {
	f := newProject(t, nil)
	d := f.Daemon
	out, err := d.Team.StartProject(t.Context(), model.Registration{
		SessionRef: model.SessionRef{Origin: d.HTTP.Origin(), Session: "cs_grant"},
		CWD:        d.Workspace, Name: "Grant test", RequestID: "create-space",
	}, "check grant")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	space := out.Space
	before, found, err := d.Store.GetExecution(store.Router, space)
	if err != nil || !found || before.State != "running" {
		t.Fatalf("Router before grant change: %+v, %v", before, err)
	}
	d.Token = "other-daemon-grant"
	if err := d.notify(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, found, err := d.Store.GetExecution(store.Router, space)
	if err != nil || !found || after.State != before.State || after.Claim != before.Claim {
		t.Fatalf("Router after grant change: %+v, %v", after, err)
	}
	proof, err := d.Host.Inspect(t.Context(), before.Claim)
	if err != nil || !proof.Verified {
		t.Fatalf("original Router was retired: %+v, %v", proof, err)
	}
}
