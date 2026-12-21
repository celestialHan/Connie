package protocol

import "testing"

func TestSpawnApprovalPreservesBindingHash(t *testing.T) {
	// A fixed vector catches incompatible changes even when both endpoints upgrade together.
	approval := SpawnApproval{
		SpawnID: "spawn-a", SpaceID: "space-b", DaemonID: "daemon-c",
		Role: "reviewer", CWD: "/tmp/<项目>&", AgentType: "codex",
		Reason: "review\u2028line\u2029\\u2028", ExpiresAt: 1700000000123,
	}
	const want = "17755ab44feec12f2bdd6ef74c7d3ed22a8da76731bff891a330e23560f4d244"
	if got := approval.ComputeBindingHash(); got != want {
		t.Fatalf("binding hash = %s, want %s", got, want)
	}
}
