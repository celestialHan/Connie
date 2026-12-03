package host

import (
	"context"
	"encoding/json"
	"testing"
)

func TestRouterCommandApproval(t *testing.T) {
	const payload = `{"threadId":"thread","turnId":"turn","itemId":"item","command":"touch demo","cwd":"/workspace/project"}`
	for _, tt := range []struct {
		name, role, payload, want string
		active, approve, prompted bool
	}{
		{"approve once", "router", payload, "accept", true, true, true},
		{"reject", "router", payload, "decline", true, false, true},
		{"inactive turn", "router", payload, "decline", false, true, false},
		{"Worker", "worker", payload, "decline", true, true, false},
		{"different turn", "router", `{"threadId":"thread","turnId":"different","itemId":"item","command":"touch demo","cwd":"/workspace/project"}`, "decline", true, true, false},
		{"network request", "router", `{"threadId":"thread","turnId":"turn","itemId":"item","command":"touch demo","cwd":"/workspace/project","networkApprovalContext":{}}`, "decline", true, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := Runtime{role: tt.role, caps: Capabilities{Backend: "app-server"}}
			b := binding{active: tt.active, token: "token", proof: Evidence{Thread: "thread", Turn: "turn"}}
			var prompted bool
			r.tools = func(_ context.Context, proof Evidence, _, _, name string, args map[string]string) (any, error) {
				prompted = true
				if name != "command_approval" || proof.Turn != "turn" || args["command"] != "touch demo" || args["cwd"] != "/workspace/project" {
					t.Fatalf("invalid prompt: %q %v", name, args)
				}
				return tt.approve, nil
			}
			if got := r.commandApproval(t.Context(), &b, json.RawMessage(tt.payload))["decision"]; got != tt.want || prompted != tt.prompted {
				t.Fatalf("decision = %q, prompted = %t", got, prompted)
			}
		})
	}
}

func TestRouterCommandApprovalRejectsAfterContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := Runtime{role: "router", caps: Capabilities{Backend: "app-server"}}
	b := binding{active: true, token: "token", proof: Evidence{Thread: "thread", Turn: "turn"}}
	r.tools = func(context.Context, Evidence, string, string, string, map[string]string) (any, error) {
		cancel()
		return true, nil
	}
	raw := json.RawMessage(`{"threadId":"thread","turnId":"turn","itemId":"item","command":"touch demo","cwd":"/workspace/project"}`)
	if got := r.commandApproval(ctx, &b, raw)["decision"]; got != "decline" {
		t.Fatalf("approval accepted after cancellation: %q", got)
	}
}
