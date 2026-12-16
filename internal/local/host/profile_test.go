package host

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connie/internal/pkg/privatefs"
)

func profileFixture(t *testing.T) (string, string, *Runtime) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	base := filepath.Join(dir, "connie")
	source := filepath.Join(dir, "personal")
	t.Setenv("CODEX_HOME", source)
	for _, d := range []string{source, filepath.Join(base, "config"), filepath.Join(base, "router-home"), filepath.Join(base, "worker-home"), filepath.Join(base, "work")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	r := &Runtime{role: "router", home: filepath.Join(base, "router-home")}
	r.worker = &Runtime{role: "worker", home: filepath.Join(base, "worker-home")}
	return base, source, r
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLocalProfileSelectionAndCleanup(t *testing.T) {
	base, source, r := profileFixture(t)
	writeFixture(t, filepath.Join(source, "auth.json"), "private-token")
	writeFixture(t, filepath.Join(source, "instructions.md"), "local guide")
	writeFixture(t, filepath.Join(source, "config.json"), `{"model":"old","hooks":"forbidden"}`)
	cfg := `model="chosen"
approval_policy="never"
sandbox_mode="danger-full-access"
[mcp_servers.keep]
command="local"
[mcp_servers.skip]
command="skip"
[mcp_servers.skip.env]
secret="hidden-token"
`
	writeFixture(t, filepath.Join(source, "config.toml"), cfg)
	writeFixture(t, filepath.Join(base, "config", "router-mcp.toml"), `[mcp_servers.keep]
command="managed"
`)
	writeFixture(t, filepath.Join(source, "sessions", "test.jsonl"), "history")
	for _, name := range []string{"red", "blue", ".hidden", "collab", "owned"} {
		writeFixture(t, filepath.Join(source, "skills", name, "SKILL.md"), "SKILL "+name)
	}
	writeFixture(t, filepath.Join(r.home, "skills", "owned", "SKILL.md"), "workspace")
	if err := os.Symlink(filepath.Join(source, "skills", "blue"), filepath.Join(source, "skills", "alias")); err != nil {
		t.Fatal(err)
	}
	policy, err := LoadPolicy(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.prepareProfile(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(filepath.Join(r.home, "auth.json")); !os.IsNotExist(err) {
		t.Fatal("implicit login")
	}
	revision := policy.revision()
	policy.Router = Profile{Auth: true, Preferences: true, Skills: Selection{Mode: "selected", Names: []string{"red", "alias", "collab", "owned"}}, MCP: Selection{Mode: "selected", Names: []string{"keep"}}}
	raw, _ := json.Marshal(policy)
	if err = r.savePolicy(raw, revision); err != nil {
		t.Fatal(err)
	}
	in, err := r.prepareProfile()
	if err != nil || !r.safeProfile() {
		t.Fatal("authorized profile rejected", err)
	}
	if _, err = r.worker.prepareProfile(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(in.instructions, "local guide") || len(in.servers) != 1 {
		t.Fatal("preferences missing")
	}
	data, err := os.ReadFile(filepath.Join(r.home, "config.toml"))
	if err != nil || !strings.Contains(string(data), "chosen") || !strings.Contains(string(data), "managed") || strings.Contains(string(data), "hidden-token") || strings.Contains(string(data), "access") || strings.Contains(string(data), "forbidden") {
		t.Fatal("unsafe settings")
	}
	for _, name := range []string{"skills/red", "skills/alias", "auth.json"} {
		if _, err := os.Readlink(filepath.Join(r.home, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"router-home/sessions", "router-home/skills/blue", "router-home/skills/.hidden", "router-home/skills/collab", "worker-home/auth.json", "worker-home/config.toml"} {
		if _, err := os.Lstat(filepath.Join(base, path)); !os.IsNotExist(err) {
			t.Fatal(path)
		}
	}
	settings, err := r.CodexSettings("project")
	view, _ := json.Marshal(settings)
	if err != nil || strings.Contains(string(view), source) || strings.Contains(string(view), "token") || strings.Contains(string(view), "guide") {
		t.Fatal("private values exposed")
	}
	if err := os.Remove(filepath.Join(source, "skills", "red", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err = r.prepareProfile(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(filepath.Join(r.home, "skills", "red")); !os.IsNotExist(err) {
		t.Fatal("stale skill")
	}
	stale := policy
	policy.Router = policy.Worker
	raw, _ = json.Marshal(policy)
	if err = r.savePolicy(raw, settings["revision"].(string)); err != nil {
		t.Fatal(err)
	}
	if r.safeProfile() {
		t.Fatal("shared login still usable")
	}
	if _, err = r.prepareProfile(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"auth.json", "config.toml", "skills/alias"} {
		if _, err = os.Lstat(filepath.Join(r.home, name)); !os.IsNotExist(err) {
			t.Fatal("not revoked", name)
		}
	}
	stale.Worker.Preferences = true
	raw, _ = json.Marshal(stale)
	if err := r.savePolicy(raw, settings["revision"].(string)); err != ErrStalePolicy {
		t.Fatal("stale settings could restore revoked grants", err)
	}
	if saved, err := LoadPolicy(base); err != nil || saved.revision() != policy.revision() {
		t.Fatal("revoked policy changed", err)
	}
	for path, want := range map[string]string{filepath.Join(source, "auth.json"): "private-token", filepath.Join(source, "config.toml"): cfg, filepath.Join(source, "skills", "blue", "SKILL.md"): "SKILL blue", filepath.Join(r.home, "skills", "owned", "SKILL.md"): "workspace"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatal("source or workspace modified")
		}
	}
}

func TestInterruptedProfileSyncCanBeRevoked(t *testing.T) {
	base, source, r := profileFixture(t)
	dir := filepath.Join(r.home, "skills")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	link := func(target, path string) {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	manifest := filepath.Join(r.home, ".connie-profile.json")
	personal := filepath.Join(source, "skills", "personal")
	writeFixture(t, filepath.Join(personal, "SKILL.md"), "personal")
	writeFixture(t, filepath.Join(source, "auth.json"), "synthetic")
	previous := managedProfile{Links: map[string]string{"prior": personal}}
	link(personal, filepath.Join(dir, "prior"))
	link(personal, filepath.Join(dir, "user"))
	config := "model = 'test'"
	next := managedProfile{Links: map[string]string{"added": personal, "replaced": personal},
		Auth: filepath.Join(source, "auth.json"), ConfigHash: profileHash([]byte(config))}
	if err := previous.stage(manifest, next); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(r.home, "config.toml"), config)
	link(personal, filepath.Join(dir, "added"))
	link(next.Auth, filepath.Join(r.home, "auth.json"))
	writeFixture(t, filepath.Join(dir, "replaced", "SKILL.md"), "mine")
	// Simulate a restart before the manifest was committed, with sharing off.
	restarted := &Runtime{role: "router", home: filepath.Join(base, "router-home")}
	for range 2 {
		if _, err := restarted.prepareProfile(); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"skills/prior", "skills/added", "auth.json", "config.toml"} {
		if _, err := os.Lstat(filepath.Join(r.home, name)); !os.IsNotExist(err) {
			t.Fatalf("managed file survived revocation: %s", name)
		}
	}
	if target, err := os.Readlink(filepath.Join(dir, "user")); err != nil || target != personal {
		t.Fatal("untracked link changed")
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "replaced", "SKILL.md")); err != nil || string(raw) != "mine" {
		t.Fatal("user replacement changed")
	}
	var final managedProfile
	if privatefs.ReadJSON(manifest, &final) != nil || final.Pending != nil || len(final.Links) > 0 || final.Auth != "" || final.ConfigHash != "" {
		t.Fatal("incomplete recovery")
	}
}

func TestInvalidPersonalProfile(t *testing.T) {
	base, source, r := profileFixture(t)
	writeFixture(t, filepath.Join(source, "auth.json"), "secret")
	writeFixture(t, filepath.Join(r.home, "auth.json"), "existing")
	p, _ := LoadPolicy(base)
	revision := p.revision()
	p.Router.Auth = true
	raw, _ := json.Marshal(p)
	if r.savePolicy(raw, revision) == nil {
		t.Fatal("overwrote existing login")
	}
	p.Router.Auth = false
	p.Worker.MCP.Mode = "everything"
	raw, _ = json.Marshal(p)
	if r.savePolicy(raw, revision) == nil {
		t.Fatal("unknown selection")
	}
	if err := os.Symlink(source, filepath.Join(r.worker.home, "sessions")); err != nil {
		t.Fatal(err)
	}
	if r.worker.safeProfile() {
		t.Fatal("personal history linked")
	}
	if err := privatefs.WriteJSON(filepath.Join(base, "config", "codex.json"), map[string]string{"bogus": "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.prepareProfile(); err == nil {
		t.Fatal("malformed policy")
	}
}

func TestNewCodexDetectedWithoutRestart(t *testing.T) {
	base, _, fixture := profileFixture(t)
	t.Setenv("CONNIE_CODEX_BIN", filepath.Join(base, "codex"))
	r := New(t.Context(), fixture.home, filepath.Join(base, "work"), "app-server", false)
	defer r.Close()
	r.EnableWorker(fixture.worker.home, filepath.Join(base, "work"))
	if r.Probe().CLI || r.Probe().Authenticated || r.Probe().Resume {
		t.Fatal(r.Probe())
	}
	installSyntheticCodex(t, base)
	changes := 0
	r.RefreshProfiles(func() { changes++ })
	if c := r.Probe(); changes != 1 || !c.CLI || !c.Authenticated || !c.Resume || !c.BackgroundSpawn || c.State != "ready" {
		t.Fatal(c, changes)
	}
	if r.recoveryStatus("space") != "unverified" {
		t.Fatal("probe assumed a restorable session")
	}
	r.recordRecovery("space", false)
	if r.RouterApprovalStatus("space").RouterIssue != "resume_failed" {
		t.Fatal("missing recovery error")
	}
	r.recordRecovery("space", true)
	if r.RouterApprovalStatus("space").RouterIssue != "" {
		t.Fatal("stale recovery error")
	}
}

func TestRefreshKeepsWorkerCapabilitiesDuringProbe(t *testing.T) {
	base, _, fixture := profileFixture(t)
	installSyntheticCodex(t, base)
	r := New(t.Context(), fixture.home, filepath.Join(base, "work"), "app-server", false)
	defer r.Close()
	r.EnableWorker(fixture.worker.home, filepath.Join(base, "work"))
	before := r.Probe()
	if !before.Exclusive || !before.Steer || !before.BackgroundSpawn {
		t.Fatal(before)
	}
	bin := os.Getenv("CONNIE_CODEX_BIN")
	body, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	delay := `if [ -f "$CODEX_HOME/pause" ]; then
  touch "$CODEX_HOME/probing"
  while [ -f "$CODEX_HOME/pause" ]; do sleep 0.01; done
fi
`
	writeFixture(t, bin, strings.Replace(string(body), "#!/bin/sh\n", "#!/bin/sh\n"+delay, 1))
	pause := filepath.Join(r.worker.home, "pause")
	writeFixture(t, pause, "")
	done := make(chan struct{})
	go func() { defer close(done); r.refreshProfiles(true, func() {}) }()
	defer func() { _ = os.Remove(pause); <-done }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(r.worker.home, "probing")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker probe did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := r.Probe(); got != before {
		t.Fatalf("partial capabilities visible during probe: %+v", got)
	}
	if err := os.Remove(pause); err != nil {
		t.Fatal(err)
	}
	<-done
	if got := r.Probe(); got != before {
		t.Fatal(got)
	}
}

func TestCodexAccountEvidence(t *testing.T) {
	for _, tc := range []struct {
		line       string
		login, key bool
	}{
		{"Not logged in", false, false}, {"Logged in using ChatGPT", true, false}, {"API key configured - placeholder", false, true}, {"unknown", false, false},
	} {
		if login, key := parseLoginStatus(tc.line); login != tc.login || key != tc.key {
			t.Fatal("incorrect login evidence")
		}
	}
}

func TestReadOnlyMCPRequiresDisabledEntry(t *testing.T) {
	allowed := map[string]any{"fixture": map[string]string{"command": "local"}}
	enabled := map[string]json.RawMessage{"fixture": json.RawMessage(`{"enabled":true}`)}
	disabled := map[string]json.RawMessage{"fixture": json.RawMessage(`{"enabled":false}`)}
	if validServers(enabled, allowed, false) || !validServers(disabled, allowed, false) || validServers(enabled, nil, true) || !validServers(enabled, allowed, true) || validServers(disabled, allowed, true) {
		t.Fatal("unexpected MCP policy")
	}
}
