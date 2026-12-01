package host

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
)

// CodexThreadName reads the latest user-visible title recorded for a native Codex thread.
func CodexThreadName(home, thread string) string {
	if !filepath.IsAbs(home) || !nativeID.MatchString(thread) {
		return ""
	}
	path := filepath.Join(home, "session_index.jsonl")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()

	var name string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) == nil && entry.ID == thread {
			name = entry.Name
		}
	}
	return name
}
