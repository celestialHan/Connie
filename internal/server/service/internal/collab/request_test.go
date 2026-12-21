package collab

import (
	"testing"

	"connie/internal/server/model"
)

func TestControlledAgentTypesRequireRegistrationAndServerSupport(t *testing.T) {
	rules := New()
	caps := model.Object{"tools": []any{"claude_code", "codex", "codex"}}
	if rules.HasControlledAgentType(caps, "claude_code") || rules.CheckControlledAgentType("trae") != model.NotReady || rules.CheckControlledAgentType("") != model.Invalid {
		t.Fatal("discovery alone must not authorize controlled execution")
	}
	caps["tools"] = rules.RegisteredAgentTypes(caps)
	if len(rules.RegisteredAgentTypes(caps)) != 1 || !rules.HasControlledAgentType(caps, "codex") || rules.HasControlledAgentType(model.Object{}, "codex") {
		t.Fatal("controlled tool not matched against registration")
	}
}
