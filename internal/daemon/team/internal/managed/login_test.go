package managed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connie/internal/daemon/runtime"
)

func TestLoginMissingProfiles(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	router, worker, cwd := filepath.Join(base, "router"), filepath.Join(base, "worker"), filepath.Join(base, "cwd")
	for _, dir := range []string{router, worker, cwd} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	installSyntheticCodex(t, base)
	bin := os.Getenv("CONNIE_CODEX_BIN")
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(string(data), `"login status") echo "Logged in";;`, `"login status") test -f "$CODEX_HOME/done" || exit 1; echo "Logged in";;
 "login ") echo login >> "$CODEX_HOME/done";;`, 1)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r := newHost(t.Context(), Config{RouterHome: router, RouterWork: cwd, WorkerHome: worker, Workspace: cwd})
	defer r.Close()
	if role, busy := r.Profiles().LoginStatus(); role != "router" || busy {
		t.Fatal(role, busy)
	}
	done := make(chan struct{}, 4)
	for range 2 {
		r.Profiles().LoginMissing(func() { done <- struct{}{} })
	}
	for range 2 {
		select {
		case <-done:
		case <-time.After(12 * time.Second):
			t.Fatal(r.Probe())
		}
	}
	if role, _ := r.Profiles().LoginStatus(); role != "" || r.Probe().State != "ready" {
		t.Fatal(role, r.Probe())
	}
	for _, dir := range []string{router, worker} {
		if data, err := os.ReadFile(filepath.Join(dir, "done")); err != nil || string(data) != "login\n" {
			t.Fatal("expected one login per profile")
		}
	}
}

func TestProbeRejectsMismatchedEphemeralThread(t *testing.T) {
	base, _, fixture := profileFixture(t)
	installSyntheticCodex(t, base)
	cwd := filepath.Join(base, "mismatched-thread")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	r := newHost(t.Context(), Config{RouterHome: fixture.home, RouterWork: cwd})
	defer r.Close()
	if caps := r.Probe(); !caps.Authenticated || caps.Resume || caps.Reason != "native_thread_unverified" {
		t.Fatal(caps)
	}
	ctx := t.Context()
	if session, err := runtime.Local().OpenSession(ctx, ctx, runtime.Config{Environment: r.currentEnvironment(), LaunchPolicy: runtime.LaunchPolicy{CWD: cwd}}); err != runtime.ErrUnavailable {
		runtime.Local().CloseSession(session)
		t.Fatal("failed probe allowed a launch", err)
	}
}

func TestLoginProbeRejectsReplacedExecutable(t *testing.T) {
	base, _, fixture := profileFixture(t)
	installSyntheticCodex(t, base)
	r := newHost(t.Context(), Config{RouterHome: fixture.home, RouterWork: filepath.Join(base, "work")})
	defer r.Close()
	original := r.currentEnvironment()
	if !r.Probe().Resume {
		t.Fatal(r.Probe())
	}
	other := t.TempDir()
	installSyntheticCodex(t, other)
	if fresh := r.probeProfile(t.Context(), original); fresh.environment != nil || fresh.caps.Resume {
		t.Fatal("accepted a different executable during pinned recheck")
	}
	if r.currentEnvironment() != original {
		t.Fatal("replaced the published environment")
	}
}
