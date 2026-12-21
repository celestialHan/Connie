package router

import (
	"context"
	"errors"
	"testing"

	"connie/internal/daemon/auth"
	"connie/internal/daemon/daemontest"
	"connie/internal/daemon/model"
	"connie/internal/daemon/runtime"
	"connie/internal/daemon/store"
	"connie/internal/daemon/team/internal/managed"
	"connie/internal/daemon/team/internal/shared"
)

func TestSlotCountsDurableAndPendingStartsOnce(t *testing.T) {
	l := Router{Resources: shared.Resources{Store: daemontest.Store(t)}}
	for _, space := range []string{"one", "two", "three"} {
		release, err := l.reserveSlot(space)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := l.Store.SaveExecution(store.Router, model.Execution{ID: space, Space: space, State: "starting", Spec: model.Spec{Claim: space}}); err != nil {
			t.Fatal(err)
		}
	}
	if release, err := l.reserveSlot("four"); err != runtime.ErrBusy {
		if release != nil {
			release()
		}
		t.Fatalf("capacity bypassed: %v", err)
	}
}

type pendingWakeHost struct {
	managed.Host
	inputs []model.Spec
}

func (*pendingWakeHost) Probe() runtime.Capabilities {
	return runtime.Capabilities{Resume: true}
}

func (h *pendingWakeHost) Input(ctx context.Context, spec model.Spec, text string, images ...runtime.Image) (model.Evidence, error) {
	h.inputs = append(h.inputs, spec)
	return model.Evidence{}, nil
}

func TestWakeResumesOnlyAfterOriginalStartConfirmation(t *testing.T) {
	db := daemontest.Store(t)
	client := &auth.Client{Token: "controller"}
	h := &pendingWakeHost{}
	event := model.Event{Kind: "wake", ID: "wake-id", Space: "project"}
	r := model.Execution{
		ID: event.Space, Space: event.Space, State: "running", ControllerGrant: auth.Digest([]byte(client.Token)),
		Spec: model.Spec{Work: event.ID, Claim: "original", Session: "router"},
	}
	if err := db.StageStart(store.Router, &r, object{}); err != nil {
		t.Fatal(err)
	}
	pending := errors.New("pending confirmation")
	result := pending
	router := &Router{Resources: shared.Resources{Client: client, Store: db}, Host: h,
		FlushClaim: func(ctx context.Context, claim string, seq int64) error {
			if claim != r.Claim || seq != r.PendingStartSeq {
				t.Fatalf("wrong start event: %s %d", claim, seq)
			}
			return result
		},
	}
	if err := router.wake(t.Context(), event); !errors.Is(err, pending) || len(h.inputs) != 0 {
		t.Fatalf("early wake: %v, %d inputs", err, len(h.inputs))
	}
	result = nil
	for range 2 {
		if err := router.wake(t.Context(), event); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.inputs) != 1 || h.inputs[0].Space != r.Space || h.inputs[0].Session != r.Session || h.inputs[0].Work != "start:"+event.ID {
		t.Fatalf("expected one wake for the original session: %+v", h.inputs)
	}
}
