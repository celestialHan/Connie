package host

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

const routerApprovalPayload = `{"threadId":"thread","turnId":"turn","itemId":"item","command":"touch demo","cwd":"/workspace/project"}`

func approvalRuntime() (*Runtime, *binding) {
	b := &binding{active: true, token: "token", proof: Evidence{
		Spec: Spec{Space: "space", Claim: "claim"}, Thread: "thread", Turn: "turn", Verified: true,
	}}
	return &Runtime{
		role: "router", mode: "real", serverOrigin: "http://127.0.0.1:8787",
		caps: Capabilities{Backend: "app-server"}, binding: map[string]*binding{"claim": b},
	}, b
}

func waitForRouterApproval(t *testing.T, r *Runtime, b *binding) <-chan string {
	t.Helper()
	result := make(chan string, 1)
	go func() {
		result <- r.commandApproval(t.Context(), b, json.RawMessage(routerApprovalPayload))["decision"]
	}()
	synctest.Wait()
	if r.RouterApprovalStatus(b.proof.Space).Pending == nil {
		t.Fatal("expected a pending command")
	}
	return result
}

func TestRouterCommandDecisions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, b := approvalRuntime()
		for _, tt := range []struct{ action, state, decision string }{
			{"reject", "rejected", "decline"},
			{"approve", "approved", "accept"},
		} {
			result := waitForRouterApproval(t, r, b)
			req := r.RouterApprovalStatus("space").Pending
			if req.Command != "touch demo" || req.CWD != "/workspace/project" || req.ExpiresAt != time.Now().Add(routerCommandApprovalTimeout).UnixMilli() {
				t.Fatalf("unexpected pending command: %+v", req)
			}
			if _, err := r.ResolveRouterApproval("other-space", req.ID, tt.action); !errors.Is(err, ErrBinding) {
				t.Fatalf("cross-project response returned %v", err)
			}
			if state, err := r.ResolveRouterApproval("space", req.ID, tt.action); err != nil || state != tt.state {
				t.Fatalf("response returned %q, %v", state, err)
			}
			if got := <-result; got != tt.decision {
				t.Fatalf("native decision = %q, want %q", got, tt.decision)
			}
			if _, err := r.ResolveRouterApproval("space", req.ID, tt.action); !errors.Is(err, ErrBinding) {
				t.Fatalf("repeated response returned %v", err)
			}
		}

		result := waitForRouterApproval(t, r, b)
		id := r.RouterApprovalStatus("space").Pending.ID
		time.Sleep(routerCommandApprovalTimeout)
		if _, err := r.ResolveRouterApproval("space", id, "approve_session"); !errors.Is(err, ErrBinding) {
			t.Fatalf("expired approval returned %v", err)
		}
		if got := <-result; got != "decline" {
			t.Fatalf("expired decision = %q", got)
		}
	})
}

func TestRouterSessionApprovalCanBeRevokedAndDoesNotSurviveReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, b := approvalRuntime()
		enable := func() string {
			t.Helper()
			result := waitForRouterApproval(t, r, b)
			id := r.RouterApprovalStatus("space").Pending.ID
			if state, err := r.ResolveRouterApproval("space", id, "approve_session"); err != nil || state != "session_approved" {
				t.Fatalf("session approval returned %q, %v", state, err)
			}
			if got := <-result; got != "accept" || r.RouterApprovalStatus("space").SessionApprovalID != id {
				t.Fatalf("session approval did not take effect: %q", got)
			}
			return id
		}
		id := enable()
		b.proof.Turn = "later-turn"
		differentCommand := json.RawMessage(`{"threadId":"thread","turnId":"later-turn","itemId":"new-item","command":"echo demo","cwd":"/other"}`)
		other := &binding{active: true, token: "token", proof: b.proof}
		other.proof.Space, other.proof.Claim, other.proof.Turn = "other-space", "other-claim", "turn"
		r.binding["other-claim"] = other
		if got := r.commandApproval(t.Context(), b, differentCommand)["decision"]; got != "accept" {
			t.Fatalf("later command in same session = %q", got)
		}
		if r.RouterApprovalStatus("other-space").SessionApprovalID != "" {
			t.Fatal("session approval appeared in another project")
		}
		otherResult := waitForRouterApproval(t, r, other)
		r.closeBinding(other)
		if got := <-otherResult; got != "decline" {
			t.Fatalf("closing another session returned %q", got)
		}

		if _, err := r.ResolveRouterApproval("space", "stale-id", "revoke_session"); !errors.Is(err, ErrBinding) {
			t.Fatalf("stale revocation returned %v", err)
		}
		if state, err := r.ResolveRouterApproval("space", id, "revoke_session"); err != nil || state != "session_revoked" {
			t.Fatalf("revocation returned %q, %v", state, err)
		}
		b.proof.Turn = "turn"
		enable()

		proof := b.proof
		r.closeBinding(b)
		b = &binding{active: true, token: "new-token", proof: proof}
		r.binding[proof.Claim] = b
		if r.RouterApprovalStatus("space").SessionApprovalID != "" {
			t.Fatal("session approval was inherited by the replacement binding")
		}
		result := waitForRouterApproval(t, r, b)
		r.RetireRouter(proof.Spec)
		if got := <-result; got != "decline" {
			t.Fatalf("retiring a session returned %q", got)
		}
	})
}

func TestRouterSessionApprovalRespectsNativeCommandChecks(t *testing.T) {
	for _, tt := range []struct{ name, payload, turn, role, origin string }{
		{"worker", routerApprovalPayload, "turn", "worker", "http://127.0.0.1:8787"},
		{"remote", routerApprovalPayload, "turn", "router", "https://connie.example"},
		{"different turn", routerApprovalPayload, "other-turn", "router", "http://127.0.0.1:8787"},
		{"network", `{"threadId":"thread","turnId":"turn","itemId":"item","command":"echo demo","cwd":"/work","networkApprovalContext":{}}`, "turn", "router", "http://127.0.0.1:8787"},
		{"additional permissions", `{"threadId":"thread","turnId":"turn","itemId":"item","command":"echo demo","cwd":"/work","additionalPermissions":{}}`, "turn", "router", "http://127.0.0.1:8787"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, b := approvalRuntime()
			r.role, r.serverOrigin, b.proof.Turn, b.sessionApprovalID = tt.role, tt.origin, tt.turn, "session-grant"
			if got := r.commandApproval(t.Context(), b, json.RawMessage(tt.payload))["decision"]; got != "decline" {
				t.Fatalf("native decision = %q", got)
			}
		})
	}
}

func TestWorkerCommandApprovalRequiresRouterReviewOrFallback(t *testing.T) {
	for _, scenario := range []struct {
		name, routerAnswer, userAnswer, want         string
		timeout, cancelled, noticeFails, invalidTask bool
	}{
		{name: "router rejects", routerAnswer: "reject", want: "decline"},
		{name: "router forwards", routerAnswer: "forward", userAnswer: "approve", want: "accept"},
		{name: "router cannot decide", routerAnswer: "unclear", userAnswer: "approve", want: "accept"},
		{name: "router is busy", timeout: true, userAnswer: "reject", want: "decline"},
		{name: "notice is unavailable", noticeFails: true, userAnswer: "approve", want: "accept"},
		{name: "server rejected task binding", invalidTask: true, want: "decline"},
		{name: "worker task ends while waiting", cancelled: true, want: "decline"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				router, routerBinding := approvalRuntime()
				worker := &Runtime{role: "worker", mode: "real", serverOrigin: router.serverOrigin, caps: router.caps}
				b := &binding{active: true, token: "task-token", workspace: "/workspace", reserved: "task", proof: Evidence{
					Spec:   Spec{Space: "space", Claim: "task-claim", Session: "worker-session", Task: "task", Worker: "worker"},
					Thread: "thread", Turn: "turn", Verified: true, Owned: true,
				}}
				worker.binding = map[string]*binding{b.proof.Claim: b, b.proof.Session: b}
				router.worker = worker
				routerBinding.sessionApprovalID = "router-grant"
				notices := make(chan string, 1)
				worker.workerApprovalNotice = func(ctx context.Context, proof Evidence, id string) error {
					if proof.Worker != "worker" || proof.Task != "task" || proof.Turn != "turn" {
						t.Errorf("unexpected worker notice proof: %+v", proof)
					}
					notices <- id
					if scenario.invalidTask {
						return ErrBinding
					}
					if scenario.noticeFails {
						return ErrUnavailable
					}
					return nil
				}
				if worker.approvalPolicy(false) != "never" || worker.approvalPolicy(true) != "on-request" {
					t.Fatal("unexpected Worker launch policy")
				}
				result := make(chan string, 1)
				go func() {
					result <- worker.commandApproval(t.Context(), b, json.RawMessage(routerApprovalPayload))["decision"]
				}()
				synctest.Wait()
				id := <-notices
				if !scenario.noticeFails && !scenario.invalidTask {
					if visible := router.RouterApprovalStatus("space").WorkerPending; len(visible) != 0 {
						t.Fatalf("approval shown to user before Router review: %+v", visible)
					}
					review, pending := router.WorkerApprovalForReview("space", id)
					if !pending || review.Worker != "worker" || review.Task != "task" || review.Command != "touch demo" {
						t.Fatalf("unexpected review request: %+v", review)
					}
					if _, err := router.ResolveRouterApproval("space", id, "approve"); !errors.Is(err, ErrBinding) {
						t.Fatalf("user action before handoff returned %v", err)
					}
					if _, err := router.resolveWorkerApproval("space", id, "approve", true); !errors.Is(err, ErrBinding) {
						t.Fatalf("Router approval returned %v", err)
					}
				}
				if scenario.invalidTask && len(router.RouterApprovalStatus("space").WorkerPending) != 0 {
					t.Fatal("request for an invalid task was sent to Workbench")
				}
				if _, pending := router.WorkerApprovalForReview("other-space", id); pending {
					t.Fatal("cross-project review was accepted")
				}
				if scenario.routerAnswer != "" {
					routerBinding.approvalReview = id
					reply := `{"threadId":"thread","turnId":"turn","item":{"type":"agentMessage","phase":"final_answer","text":"` + scenario.routerAnswer + `"}}`
					router.notification(routerBinding, "item/completed", json.RawMessage(reply))
					router.notification(routerBinding, "turn/completed", json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`))
				}
				if scenario.timeout {
					time.Sleep(workerApprovalReviewTimeout)
					if _, pending := router.WorkerApprovalForReview("space", id); pending {
						t.Fatal("Router could review after timeout")
					}
					if _, err := router.resolveWorkerApproval("space", id, "reject", true); !errors.Is(err, ErrBinding) {
						t.Fatalf("late Router decision returned %v", err)
					}
				}
				if scenario.cancelled {
					worker.closeBinding(b)
				}
				if scenario.userAnswer != "" {
					visible := router.RouterApprovalStatus("space").WorkerPending
					if len(visible) != 1 || visible[0].ID != id {
						t.Fatalf("user should see exactly one approval: %+v", visible)
					}
					if _, err := router.ResolveRouterApproval("other-space", id, scenario.userAnswer); !errors.Is(err, ErrBinding) {
						t.Fatalf("cross-project response returned %v", err)
					}
					if _, err := router.ResolveRouterApproval("space", id, "approve_session"); !errors.Is(err, ErrBinding) {
						t.Fatalf("session approval for Worker returned %v", err)
					}
					if _, err := router.ResolveRouterApproval("space", id, scenario.userAnswer); err != nil {
						t.Fatal(err)
					}
				}
				if got := <-result; got != scenario.want {
					t.Fatalf("native decision = %q, want %q", got, scenario.want)
				}
				if _, err := router.ResolveRouterApproval("space", id, "approve"); !errors.Is(err, ErrBinding) {
					t.Fatalf("repeated approval returned %v", err)
				}
			})
		})
	}
}
