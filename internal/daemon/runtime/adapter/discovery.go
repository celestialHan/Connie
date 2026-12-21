package adapter

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const DefaultAgentType = "codex"

type Codex struct{}

func (Codex) GetAgentType() string                           { return DefaultAgentType }
func (Codex) HomeEnv() string                                { return "CODEX_HOME" }
func (Codex) NativeID(getenv func(key string) string) string { return getenv("CODEX_THREAD_ID") }

func (Codex) Source(home, configured string) Source {
	dir := CodexHome(home, configured)
	return Source{Root: filepath.Join(dir, "sessions"), Pattern: "*/*/*/rollout-*.jsonl", Index: dir}
}

type ClaudeCode struct{}

func (ClaudeCode) GetAgentType() string { return "claude_code" }
func (ClaudeCode) HomeEnv() string      { return "CLAUDE_CONFIG_DIR" }
func (ClaudeCode) NativeID(getenv func(key string) string) string {
	return getenv("CLAUDE_CODE_SESSION_ID")
}

func (ClaudeCode) Source(home, configured string) Source {
	configured = firstHome(configured, home, ".claude")
	return Source{Root: filepath.Join(configured, "projects"), Pattern: "*/*.jsonl"}
}

type Trae struct{}

func (Trae) GetAgentType() string { return "trae" }
func (Trae) HomeEnv() string      { return "TRAECLI_HOME" }
func (Trae) NativeID(getenv func(key string) string) string {
	dir := filepath.Clean(getenv("TRAECLI_SESSION_INBOX"))
	if !filepath.IsAbs(dir) || filepath.Base(dir) != "inbox.d" {
		return ""
	}
	artifacts := filepath.Base(filepath.Dir(dir))
	if !strings.HasSuffix(artifacts, ".artifacts") {
		return ""
	}
	name := strings.TrimSuffix(strings.TrimSuffix(artifacts, ".artifacts"), ".jsonl")
	return nativeID.FindString(name)
}

func (Trae) Source(home, configured string) Source {
	configured = firstHome(configured, home, ".trae")
	cli := filepath.Join(configured, "cli")
	return Source{Root: filepath.Join(cli, "sessions"), Pattern: "*/*/*/rollout-*.jsonl", Index: cli}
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

const MaxCandidates = 24

var nativeID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Candidate struct {
	ID        string `json:"id"`
	AgentType string `json:"tool"`
	Name      string `json:"-"`
	Title     string `json:"title"`
	Directory string `json:"directory,omitempty"`
	Updated   int64  `json:"updated_at"`
	CWD       string `json:"-"`
	source    transcript
}

// Source describes one provider's local history. Allow is evaluated before reading a transcript.
type Source struct {
	AgentType, Root, Pattern, Index string
	Allow                           func(id string) bool
}

func Discover(ctx context.Context, sources []Source) []Candidate {
	if len(sources) == 0 {
		return nil
	}
	reservedPerAgentType := max(1, MaxCandidates/len(sources))
	var files []transcript
	filters := make(map[string]func(id string) bool)
	for _, entry := range sources {
		if entry.Root == "" {
			continue
		}
		filters[entry.AgentType] = entry.Allow
		for _, path := range transcriptPaths(entry.Root, entry.Pattern) {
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
			files = append(files, transcript{path, entry.AgentType, strings.ToLower(id), info.ModTime()})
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
	byAgentType := make(map[string]int)
	seen := make(map[string]bool)
	for _, file := range files {
		if ctx.Err() != nil || len(out) == MaxCandidates {
			break
		}
		if byAgentType[file.agentType] >= reservedPerAgentType && len(remaining) == MaxCandidates-reservedPerAgentType {
			continue
		}
		id := logicalID(file.agentType, file.native)
		if allow := filters[file.agentType]; seen[id] || allow != nil && !allow(id) {
			continue
		}
		cwd, guardian := file.metadata()
		if cwd == "" || guardian {
			continue
		}
		seen[id] = true
		item := Candidate{ID: id, AgentType: file.agentType, Name: sessionName(cwd, file.native),
			Updated: file.updated.UnixMilli(), CWD: cwd, source: file}
		if byAgentType[file.agentType] < reservedPerAgentType {
			byAgentType[file.agentType]++
			out = append(out, item)
		} else {
			remaining = append(remaining, item)
		}
	}
	out = append(out, remaining[:min(len(remaining), MaxCandidates-len(out))]...)
	slices.SortStableFunc(out, func(a, b Candidate) int { return cmp.Compare(b.Updated, a.Updated) })
	natives := make(map[string][]string)
	for _, item := range out {
		natives[item.AgentType] = append(natives[item.AgentType], item.source.native)
	}
	indexes := make(map[string]map[string]string)
	for _, source := range sources {
		if source.Index != "" {
			indexes[source.AgentType] = IndexedTitles(source.Index, natives[source.AgentType])
		}
	}
	for i := range out {
		item := &out[i]
		item.Title = titleLabel(indexes[item.AgentType][item.source.native])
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

func SessionID(agentType, native string) string {
	if len(native) != 36 || !nativeID.MatchString(native) {
		return ""
	}
	return logicalID(agentType, native)
}

func logicalID(agentType, native string) string {
	key := sha256.Sum256([]byte(agentType + ":" + strings.ToLower(native)))
	return "cs_" + hex.EncodeToString(key[:])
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
