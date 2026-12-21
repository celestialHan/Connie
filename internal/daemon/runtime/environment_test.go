package runtime

import "testing"

func TestCodexAccountEvidence(t *testing.T) {
	for _, tc := range []struct {
		line string
		want LoginState
	}{
		{"Not logged in", LoginState{}},
		{"Logged in using ChatGPT", LoginState{Authenticated: true}},
		{"API key configured - placeholder", LoginState{APIKeyConfigured: true}},
		{"Logged in using an API key", LoginState{APIKeyConfigured: true}},
		{"unknown", LoginState{}},
	} {
		if got := parseLoginStatus(tc.line); got != tc.want {
			t.Errorf("%q: got %+v, want %+v", tc.line, got, tc.want)
		}
	}
}
