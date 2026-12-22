package prompt

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGuidanceByRole(t *testing.T) {
	for _, tc := range []struct {
		name, text, expected string
		approval             bool
	}{
		{"router", RouterGuidance("demo", false), "connie inbox", false},
		{"router with approval", RouterGuidance("demo", true), "connie inbox", true},
		{"controlled", ControlledGuidance("demo", false), "connie inbox", false},
		{"controlled with approval", ControlledGuidance("demo", true), "connie inbox", true},
		{"cooperative", CooperativeGuidance("demo", "alice"), "--reference worker", false},
	} {
		if !strings.Contains(tc.text, tc.expected) || !strings.Contains(tc.text, "demo") ||
			strings.Contains(tc.text, "require_escalated") != tc.approval {
			t.Errorf("%s: unexpected guidance %q", tc.name, tc.text)
		}
	}
}

func TestRouterDelegationDefaultAndLimits(t *testing.T) {
	for _, approval := range []bool{false, true} {
		text := RouterGuidance("demo", approval)
		for _, rule := range []string{
			"explicit division of work, host restrictions, authorization and required approvals take priority",
			"nontrivial implementation, cross-file fixes or independent verification, default to delegation",
			"Before editing, check connie space view and connie workers list",
			"existing owners, capabilities and availability",
			"dispatch to a suitable available Worker within scope",
			"independent reviewer must be distinct from the author",
			"Parallelize only independent work", "handle authorized work yourself when allowed",
			"Request a new Worker only when needed and permitted",
		} {
			if !strings.Contains(text, rule) {
				t.Errorf("approval=%t: missing delegation rule %q", approval, rule)
			}
		}
	}
}

func TestRouterCoordinationAndAuthority(t *testing.T) {
	noApproval := RouterGuidance("demo", false)
	for _, rule := range []string{
		"Handle straightforward requests directly", "connie send to ask", "connie dispatch to assign",
		"avoid duplicate assignments",
		"waiting_for_claim", "request missing evidence", "no additional host permissions",
		"Never approve a Worker's request", "Only the triggering PMO user message",
	} {
		if !strings.Contains(noApproval, rule) {
			t.Errorf("missing Router guidance %q", rule)
		}
	}
	if strings.Contains(noApproval, "require_escalated") ||
		RouterGuidance("demo", true) != noApproval+"\n\n"+Instruction("router.approval") {
		t.Fatal("approval support must only add the dedicated approval instructions")
	}
	for _, worker := range []string{ControlledGuidance("demo", true), CooperativeGuidance("demo", "alice")} {
		if strings.Contains(worker, "connie dispatch") {
			t.Fatal("Router assignment guidance leaked into a Worker prompt")
		}
	}
}

func TestWorkerJoinedKeepsMemberNameInJSON(t *testing.T) {
	const name = "Alice \"{{worker}}\"\n{\"tool\":\"other\"}"
	header, raw, ok := strings.Cut(WorkerJoined(name, "worker-42", "codex"), "\n")
	var metadata map[string]string
	if !ok || header != Instruction("deliveries.worker-joined") || json.Unmarshal([]byte(raw), &metadata) != nil ||
		len(metadata) != 3 || metadata["session_name"] != name || metadata["worker_id"] != "worker-42" || metadata["tool"] != "codex" {
		t.Fatalf("unexpected roster metadata: %q", raw)
	}
}

func TestInstructionSubstitutions(t *testing.T) {
	for _, tc := range []struct {
		text, first, second string
	}{
		{Guidance("demo", "{{space}}"), "{{space}}", "demo"},
		{WorkerRemoved("Alice {{worker}}", "worker-42"), "Alice {{worker}}", "worker-42"},
	} {
		if !strings.Contains(tc.text, tc.first) || !strings.Contains(tc.text, tc.second) {
			t.Errorf("substitution changed literal data: %q", tc.text)
		}
	}
}

func TestInstructionFields(t *testing.T) {
	fields := map[string][]string{
		"common.identity":           {"role", "space"},
		"controlled-worker.role":    {"label"},
		"cooperative-worker.header": {"session"},
		"deliveries.router-result":  {"item"},
		"deliveries.update":         {"space"},
		"deliveries.worker-removed": {"name", "worker"},
	}
	for key, body := range instructions {
		for _, field := range fields[key] {
			token := "{{" + field + "}}"
			if !strings.Contains(body, token) {
				t.Errorf("%s missing %s", key, token)
			}
			body = strings.ReplaceAll(body, token, "")
		}
		if strings.Contains(body, "{{") || strings.Contains(body, "}}") {
			t.Errorf("%s has an unrecognized placeholder", key)
		}
		delete(fields, key)
	}
	for key := range fields {
		t.Errorf("missing instruction %s", key)
	}
}
