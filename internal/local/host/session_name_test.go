package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexThreadNameSkipsTitleAfterOverlongLine(t *testing.T) {
	dir := t.TempDir()
	const want = "应被读到的标题"
	index := `{"id":"native","thread_name":"旧标题"}` + "\n" +
		`{"id":"native","thread_name":"` + strings.Repeat("x", 70_000) + `"}` + "\n" +
		`{"id":"native","thread_name":"` + want + `"}`
	if err := os.WriteFile(filepath.Join(dir, "session_index.jsonl"), []byte(index), 0600); err != nil {
		t.Fatal(err)
	}
	if got := CodexThreadName(dir, "native"); got != want {
		t.Fatalf("CodexThreadName = %q, want %q", got, want)
	}
}
