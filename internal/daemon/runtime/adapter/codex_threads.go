package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"connie/internal/infra/privatefs"
)

// CodexThreads resolves each attached session's logical ID and working
// directory to its native thread ID.
func CodexThreads(ctx context.Context, codexHome string, sessions map[string]string) map[string]string {
	match := make(map[string]string)
	if len(sessions) == 0 {
		return match
	}
	for _, path := range transcriptPaths(filepath.Join(codexHome, "sessions"), "*/*/*/rollout-*.jsonl") {
		if ctx.Err() != nil {
			break
		}
		native := strings.ToLower(nativeID.FindString(strings.TrimSuffix(filepath.Base(path), ".jsonl")))
		if native == "" {
			continue
		}
		logical := logicalID("codex", native)
		if expected, found := sessions[logical]; found {
			file := transcript{path: path, agentType: "codex", native: native}
			directory, _ := file.metadata()
			if canonical, err := filepath.EvalSymlinks(expected); err == nil && canonical == directory {
				match[logical] = native
			}
		}
		if len(match) == len(sessions) {
			break
		}
	}
	return match
}

// CodexThreadIdle checks the last persisted turn immediately before queueing
// a reminder. Discovery alone gives no evidence that the thread is idle.
func CodexThreadIdle(ctx context.Context, home, thread string) bool {
	if !filepath.IsAbs(home) || len(thread) != 36 || !nativeID.MatchString(thread) {
		return false
	}
	files := transcriptPaths(filepath.Join(home, "sessions"), "*/*/*/rollout-*-"+thread+".jsonl")
	if len(files) != 1 || ctx.Err() != nil {
		return false
	}
	file := openRegular(files[0])
	if file == nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	// Scan a bounded tail backwards. A partial write, an unknown state or
	// a newer turn without a completion must leave the reminder pending.
	tail := make([]byte, min(info.Size(), 512<<10))
	start := info.Size() - int64(len(tail))
	if _, err := file.ReadAt(tail, start); err != nil || tail[len(tail)-1] != '\n' {
		return false
	}
	for len(tail) > 0 && ctx.Err() == nil {
		end := len(tail) - 1
		pos := bytes.LastIndexByte(tail[:end], '\n') + 1
		if pos == 0 && start > 0 {
			return false
		}
		var row struct {
			Type    string
			Payload struct{ Type string }
		}
		if json.Unmarshal(tail[pos:end], &row) != nil {
			return false
		}
		tail = tail[:pos]
		if row.Type == "turn_context" {
			return false
		}
		if row.Type != "event_msg" {
			continue
		}
		switch row.Payload.Type {
		case "task_started", "user_message":
			return false
		case "task_complete", "turn_aborted":
			current, err := file.Stat()
			return err == nil && current.Size() == info.Size() && current.ModTime().Equal(info.ModTime())
		}
	}
	return false
}

// InterruptedCodexTurn reads only the exact thread in the specified isolated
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
