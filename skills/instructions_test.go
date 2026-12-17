package skills

import (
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
		{"controlled", ControlledGuidance("demo", false), "collab tool", false},
		{"controlled with approval", ControlledGuidance("demo", true), "collab tool", true},
		{"cooperative", CooperativeGuidance("demo", "alice"), "--reference worker", false},
		{"exec", Guidance("demo", "Router"), "Router", false},
	} {
		if !strings.Contains(tc.text, tc.expected) || !strings.Contains(tc.text, "demo") ||
			strings.Contains(tc.text, "require_escalated") != tc.approval {
			t.Errorf("%s: unexpected guidance %q", tc.name, tc.text)
		}
	}
	if _, ok := Guide("../instructions/router"); ok {
		t.Fatal("internal instructions exposed as a CLI reference")
	}
}

func TestInstructionSubstitutions(t *testing.T) {
	for _, tc := range []struct {
		text, first, second string
	}{
		{Guidance("demo", "{{space}}"), "{{space}}", "demo"},
		{ExecPrompt("{{input}}", "literal %s {{tools}}"), "{{input}}", "literal %s {{tools}}"},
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
		"router.exec":               {"tools", "input"},
		"controlled-worker.role":    {"label"},
		"cooperative-worker.header": {"session"},
		"deliveries.router-notice":  {"worker"},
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
