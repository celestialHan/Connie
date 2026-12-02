package host

import "connie/server/internal/localsession"

// CodexThreadName reads the latest user-visible title recorded for a native Codex thread.
func CodexThreadName(home, thread string) string {
	if !nativeID.MatchString(thread) {
		return ""
	}
	return localsession.IndexedTitles(home, []string{thread})[thread]
}
