package agentadapter

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"connie/internal/pkg/privatefs"
)

// InterruptedCodexTurn reads only the exact thread in Connie's managed Worker
// profile. A missing or ambiguous record cannot prove that a turn stopped.
func InterruptedCodexTurn(ctx context.Context, home, cwd, thread, turn string) bool {
	if !filepath.IsAbs(home) || !filepath.IsAbs(cwd) || len(thread) != 36 || !nativeID.MatchString(thread) ||
		len(turn) != 36 || !nativeID.MatchString(turn) || privatefs.CheckDirectory(home) != nil {
		return false
	}
	files, err := fs.Glob(os.DirFS(home), "sessions/*/*/*/rollout-*-"+thread+".jsonl")
	if err != nil || len(files) != 1 || ctx.Err() != nil {
		return false
	}
	path := filepath.Join(home, filepath.FromSlash(files[0]))
	if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
		return false
	}
	file, err := privatefs.Open(path, os.O_RDONLY, false)
	if err != nil {
		return false
	}
	defer file.Close()

	var meta, started, interrupted bool
	readJSONLines(io.LimitReader(file, 16<<20), func(line []byte) bool {
		if ctx.Err() != nil || len(line) == 0 || line[len(line)-1] != '\n' {
			return false
		}
		var row struct {
			Type    string
			Payload struct {
				ID, CWD, Type, Reason string
				Turn                  string `json:"turn_id"`
			}
		}
		if json.Unmarshal(line, &row) != nil {
			return false
		}
		p := row.Payload
		if !meta {
			meta = row.Type == "session_meta" && p.ID == thread && p.CWD == cwd
			return meta
		}
		if row.Type != "event_msg" {
			return true
		}
		switch p.Type {
		case "task_started":
			if started {
				return false
			}
			started = p.Turn == turn
		case "task_complete", "turn_aborted":
			if p.Turn == turn {
				interrupted = started && p.Type == "turn_aborted" && p.Reason == "interrupted"
				return false
			}
			if started {
				return false
			}
		}
		return true
	})
	return interrupted
}
