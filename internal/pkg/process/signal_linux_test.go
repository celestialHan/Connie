package process

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func TestSignalManagedRejectsMismatchedIdentity(t *testing.T) {
	if CheckPidfd() != 0 {
		t.Skip("pidfd is unavailable")
	}
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	pid := child.Process.Pid
	for _, input := range []string{
		fmt.Sprintf("%d,incorrect-start,%s,SIGKILL", pid, strings.Repeat("0", 64)),
		fmt.Sprintf("%d,incorrect-start,%s,unsupported", pid, strings.Repeat("0", 64)),
	} {
		if code := SignalManaged(input); code != 5 {
			t.Fatalf("unexpected status %d for mismatched process", code)
		}
	}
	if err := child.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("child was not left running: %v", err)
	}
}
