package agentadapter

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// IndexedTitles reads the current display titles for the requested native IDs.
func IndexedTitles(home string, ids []string) map[string]string {
	if !filepath.IsAbs(home) || len(ids) == 0 {
		return nil
	}
	directory, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil
	}
	file := openRegular(filepath.Join(directory, "session_index.jsonl"))
	if file == nil {
		return nil
	}
	defer file.Close()
	titles := make(map[string]string, len(ids))
	for _, id := range ids {
		titles[id] = ""
	}
	readJSONLines(file, func(line []byte) bool {
		var entry struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(line, &entry) == nil {
			if _, wanted := titles[entry.ID]; wanted {
				titles[entry.ID] = entry.Name
			}
		}
		return true
	})
	return titles
}

func openRegular(path string) *os.File {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	file := os.NewFile(uintptr(fd), path)
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil
	}
	return file
}

func readJSONLines(input io.Reader, visit func(line []byte) bool) {
	reader := bufio.NewReaderSize(input, bufio.MaxScanTokenSize)
	skipping := false
	for {
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			skipping = true
			continue
		}
		if err != nil && err != io.EOF {
			return
		}
		if !skipping && !visit(line) || err == io.EOF {
			return
		}
		skipping = false
	}
}

// Display text stays in the local picker. The first user turn helps identify a
// session whose Agent has not assigned a title.
func (t transcript) titleHint() string {
	file := openRegular(t.path)
	if file == nil {
		return ""
	}
	defer file.Close()
	var title, firstMessage string
	readJSONLines(io.LimitReader(file, 256*1024), func(line []byte) bool {
		var row struct {
			Type, CustomTitle, Summary string
			Message                    struct{ Content json.RawMessage }
			Payload                    struct{ Type, Message string }
		}
		if json.Unmarshal(line, &row) != nil {
			return true
		}
		switch {
		case t.tool == "claude_code" && row.Type == "custom-title":
			title = row.CustomTitle
		case t.tool == "claude_code" && row.Type == "summary" && title == "":
			title = row.Summary
		case t.tool == "claude_code" && row.Type == "user" && firstMessage == "":
			if json.Unmarshal(row.Message.Content, &firstMessage) != nil {
				var parts []struct{ Type, Text string }
				if json.Unmarshal(row.Message.Content, &parts) == nil {
					for _, part := range parts {
						if part.Type == "text" {
							firstMessage = part.Text
							break
						}
					}
				}
			}
		case row.Type == "event_msg" && row.Payload.Type == "user_message":
			firstMessage = row.Payload.Message
			return false
		}
		return true
	})
	if title != "" {
		return title
	}
	return firstMessage
}

func titleLabel(raw string) string {
	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return ""
	}
	runes := []rune(strings.Join(parts, " "))
	if len(runes) > 96 {
		return string(runes[:95]) + "…"
	}
	return string(runes)
}
