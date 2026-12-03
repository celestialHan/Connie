package host

import "connie/internal/local/agentadapter"

// CodexThreadName reads the latest user-visible title recorded for a native Codex thread.
func CodexThreadName(home, thread string) string {
	if !nativeID.MatchString(thread) {
		return ""
	}
	return agentadapter.IndexedTitles(home, []string{thread})[thread]
}
