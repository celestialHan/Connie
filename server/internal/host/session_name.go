package host

import (
	"bufio"
	"encoding/json"
	"io"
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
	reader := bufio.NewReaderSize(file, bufio.MaxScanTokenSize)
	skipping := false
	for {
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			// Discard fragments until the end of this oversized line.
			skipping = true
			continue
		}
		if err != nil && err != io.EOF {
			return ""
		}
		if skipping {
			if err == io.EOF {
				return name
			}
			skipping = false
			continue
		}
		var entry struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.ID == thread {
			name = entry.Name
		}
		if err == io.EOF {
			return name
		}
	}
}
