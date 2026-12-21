package runtime

import (
	"slices"
	"testing"
)

func TestInheritedEnvironmentScopesAgentSettingsToDaemon(t *testing.T) {
	settings := map[string]string{
		"CONNIE_CODEX_BIN":  "/opt/agent tools/codex",
		"CODEX_HOME":        "/profiles/a=b",
		"CLAUDE_CONFIG_DIR": "/profiles/claude",
		"TRAECLI_HOME":      "",
		"SHELL":             "/bin/sh",
	}
	for key, value := range settings {
		t.Setenv(key, value)
	}
	t.Setenv("CODEX_THREAD_ID", "caller")
	t.Setenv("CONNIE_USER_TOKEN", "private")
	t.Setenv("LANG", "C")
	server, daemon := inheritedEnvironment("server"), inheritedEnvironment("daemon")
	for key, value := range settings {
		entry := key + "=" + value
		if slices.Contains(server, entry) || !slices.Contains(daemon, entry) {
			t.Errorf("%s should be inherited only by the daemon", key)
		}
	}
	for _, env := range [][]string{server, daemon} {
		if !slices.Contains(env, "LANG=C") || slices.Contains(env, "CODEX_THREAD_ID=caller") || slices.Contains(env, "CONNIE_USER_TOKEN=private") {
			t.Error("unexpected process environment inheritance")
		}
	}
}
