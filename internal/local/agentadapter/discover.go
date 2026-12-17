package agentadapter

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const MaxCandidates = 24
const reservedPerTool = MaxCandidates / 3

var nativeID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Candidate struct {
	ID        string `json:"id"`
	Tool      string `json:"tool"`
	Name      string `json:"-"`
	Title     string `json:"title"`
	Directory string `json:"directory,omitempty"`
	Updated   int64  `json:"updated_at"`
	CWD       string `json:"-"`
	source    transcript
}

type transcript struct {
	path, tool, native string
	updated            time.Time
}

// Discover collects recent native sessions and their titles for the local
// Workbench. The registration name is separate from the local title hint.
func Discover(ctx context.Context, home, codexHome, claudeHome, traeHome string) []Candidate {
	return DiscoverFiltered(ctx, home, codexHome, claudeHome, traeHome, nil)
}

type CodexAccess struct {
	Disabled bool
	Allow    func(id string) bool
}

func DiscoverFiltered(ctx context.Context, home, codexHome, claudeHome, traeHome string, access *CodexAccess) []Candidate {
	codexHome = firstHome(codexHome, home, ".codex")
	traeCLI := filepath.Join(firstHome(traeHome, home, ".trae"), "cli")
	var files []transcript
	for _, entry := range []struct {
		tool, root, pattern string
	}{
		{"codex", filepath.Join(codexHome, "sessions"), "*/*/*/rollout-*.jsonl"},
		{"claude_code", filepath.Join(firstHome(claudeHome, home, ".claude"), "projects"), "*/*.jsonl"},
		{"trae", filepath.Join(traeCLI, "sessions"), "*/*/*/rollout-*.jsonl"},
	} {
		if entry.tool == "codex" && access != nil && access.Disabled {
			continue
		}
		for _, path := range transcriptPaths(entry.root, entry.pattern) {
			if ctx.Err() != nil {
				return nil
			}
			id := nativeID.FindString(strings.TrimSuffix(filepath.Base(path), ".jsonl"))
			if id == "" {
				continue
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			files = append(files, transcript{path, entry.tool, strings.ToLower(id), info.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b transcript) int {
		if byTime := b.updated.Compare(a.updated); byTime != 0 {
			return byTime
		}
		return cmp.Compare(a.path, b.path)
	})
	out := make([]Candidate, 0, MaxCandidates)
	var remaining []Candidate
	byTool := make(map[string]int)
	seen := make(map[string]bool)
	for _, file := range files {
		if ctx.Err() != nil || len(out) == MaxCandidates {
			break
		}
		if byTool[file.tool] >= reservedPerTool && len(remaining) == MaxCandidates-reservedPerTool {
			continue
		}
		id := logicalID(file.tool, file.native)
		if seen[id] || file.tool == "codex" && access != nil && access.Allow != nil && !access.Allow(id) {
			continue
		}
		cwd, guardian := file.metadata()
		if cwd == "" || guardian {
			continue
		}
		seen[id] = true
		item := Candidate{ID: id, Tool: file.tool, Name: sessionName(cwd, file.native),
			Updated: file.updated.UnixMilli(), CWD: cwd, source: file}
		if byTool[file.tool] < reservedPerTool {
			byTool[file.tool]++
			out = append(out, item)
		} else {
			remaining = append(remaining, item)
		}
	}
	out = append(out, remaining[:min(len(remaining), MaxCandidates-len(out))]...)
	slices.SortStableFunc(out, func(a, b Candidate) int { return cmp.Compare(b.Updated, a.Updated) })
	natives := make(map[string][]string)
	for _, item := range out {
		natives[item.Tool] = append(natives[item.Tool], item.source.native)
	}
	indexes := map[string]map[string]string{
		"codex": IndexedTitles(codexHome, natives["codex"]),
		"trae":  IndexedTitles(traeCLI, natives["trae"]),
	}
	for i := range out {
		item := &out[i]
		item.Title = titleLabel(indexes[item.Tool][item.source.native])
		if item.Title == "" {
			item.Title = titleLabel(item.source.titleHint())
		}
		dir := filepath.Base(item.CWD)
		if dir != "new-chat" && !strings.HasPrefix(dir, "g-p-") {
			item.Directory = titleLabel(dir)
		}
		if item.Title == "" {
			item.Title = "未命名会话"
		}
	}
	return out
}

// FromEnvironment matches the identity selected in the Workbench when a CLI
// command runs inside that native Agent session.
func FromEnvironment(getenv func(key string) string) (string, string) {
	traeDir := filepath.Clean(getenv("TRAECLI_SESSION_INBOX"))
	var trae string
	if filepath.IsAbs(traeDir) && filepath.Base(traeDir) == "inbox.d" {
		artifacts := filepath.Base(filepath.Dir(traeDir))
		if strings.HasSuffix(artifacts, ".artifacts") {
			trae = nativeID.FindString(strings.TrimSuffix(strings.TrimSuffix(artifacts, ".artifacts"), ".jsonl"))
		}
	}
	for _, entry := range []struct{ tool, id string }{
		{"claude_code", getenv("CLAUDE_CODE_SESSION_ID")}, {"trae", trae}, {"codex", getenv("CODEX_THREAD_ID")},
	} {
		if len(entry.id) == 36 && nativeID.MatchString(entry.id) {
			return logicalID(entry.tool, entry.id), entry.tool
		}
	}
	return "", ""
}

func logicalID(tool, native string) string {
	key := sha256.Sum256([]byte(tool + ":" + strings.ToLower(native)))
	return "cs_" + hex.EncodeToString(key[:])
}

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
			file := transcript{path: path, tool: "codex", native: native}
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

// Resolve the configured root once. openRegular still rejects links within
// the transcript tree and at the file itself.
func transcriptPaths(root, pattern string) []string {
	directory, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	paths, _ := fs.Glob(os.DirFS(directory), pattern)
	for i, path := range paths {
		paths[i] = filepath.Join(directory, filepath.FromSlash(path))
	}
	return paths
}

func CodexHome(home, configured string) string {
	return firstHome(configured, home, ".codex")
}

func firstHome(configured, home, fallback string) string {
	if filepath.IsAbs(configured) {
		return filepath.Clean(configured)
	}
	return filepath.Join(home, fallback)
}

func (t transcript) metadata() (directory string, guardian bool) {
	file := openRegular(t.path)
	if file == nil {
		return "", false
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, 256*1024))
	scanner.Buffer(make([]byte, 4096), 128*1024)
	for scanner.Scan() {
		var row struct {
			Type, CWD, SessionID string
			Payload              struct {
				ID, CWD      string
				ThreadSource string          `json:"thread_source"`
				Source       json.RawMessage `json:"source"`
			}
		}
		if json.Unmarshal(scanner.Bytes(), &row) != nil {
			continue
		}
		recordID, cwd := row.Payload.ID, row.Payload.CWD
		if t.tool == "claude_code" {
			recordID, cwd = row.SessionID, row.CWD
		} else if row.Type != "session_meta" {
			return "", false
		}
		if strings.EqualFold(recordID, t.native) && filepath.IsAbs(cwd) {
			canonical, err := filepath.EvalSymlinks(cwd)
			if err != nil {
				return "", false
			}
			if info, err := os.Stat(canonical); err == nil && info.IsDir() {
				return canonical, t.tool == "codex" && isGuardianReview(row.Payload.ThreadSource, row.Payload.Source)
			}
			return "", false
		}
	}
	return "", false
}

func isGuardianReview(threadSource string, source json.RawMessage) bool {
	if threadSource == "guardian_review" {
		return true
	}
	var origin struct {
		Subagent struct{ Other string }
	}
	return json.Unmarshal(source, &origin) == nil && origin.Subagent.Other == "guardian"
}

func sessionName(cwd, native string) string {
	base := []rune(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || strings.ContainsRune(" -_.()", r) {
			return r
		}
		return ' '
	}, filepath.Base(cwd)))
	name := strings.TrimSpace(string(base[:min(len(base), 40)]))
	if name == "" {
		name = "会话"
	}
	return name + " · " + native[len(native)-8:]
}

func Tool(value string) string {
	switch value {
	case "", "codex":
		return "codex"
	case "claude_code", "trae":
		return value
	default:
		return ""
	}
}
