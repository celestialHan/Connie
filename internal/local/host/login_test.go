package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	r := New(t.Context(), router, cwd, "app-server", false)
	defer r.Close()
	r.EnableWorker(worker, cwd)
	if role, busy := r.LoginStatus(); role != "router" || busy {
		t.Fatal(role, busy)
	}
	done := make(chan struct{}, 4)
	for range 2 {
		r.LoginMissing(func() { done <- struct{}{} })
	}
	for range 2 {
		select {
		case <-done:
		case <-time.After(12 * time.Second):
			t.Fatal(r.Probe())
		}
	}
	if role, _ := r.LoginStatus(); role != "" || r.Probe().State != "ready" {
		t.Fatal(role, r.Probe())
	}
	for _, dir := range []string{router, worker} {
		if data, err := os.ReadFile(filepath.Join(dir, "done")); err != nil || string(data) != "login\n" {
			t.Fatal("expected one login per profile")
		}
	}
}
