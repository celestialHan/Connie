package cli

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"connie/internal/serverapi"
	"connie/skills"
)

func TestRejectRemovedRouterBackend(t *testing.T) {
	for _, args := range [][]string{{"up", "--router-backend", "exec"}, {"daemon", "start", "--router-backend", "app-server"}, {"daemon", "run", "--router-backend=exec"}} {
		if _, err := parseCommand(invocation{Root: args[0]}, args[1:]); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestRejectRemovedWorkspaceList(t *testing.T) {
	if _, err := parseCommand(invocation{Root: "workspace"}, []string{"list"}); err == nil {
		t.Fatal("accepted removed workspace command")
	}
}

func TestRejectRemovedWorkerIntervention(t *testing.T) {
	for _, args := range [][]string{
		{"status", "--worker", "id", "--intervene"},
		{"daemon", "status", "--worker", "id", "--intervene"},
		{"doctor", "--worker", "id", "--intervene"},
	} {
		if _, err := parseCommand(invocation{Root: args[0]}, args[1:]); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestRejectManualControlledSession(t *testing.T) {
	for _, args := range [][]string{
		{"session", "open", "--tool", "codex", "--cwd", "/tmp"},
		{"attach", "--mode", "controlled", "--space", "space", "--session", "session"},
		{"collab", "start", "--mode=controlled", "--project-name", "project", "--session", "session"},
	} {
		if _, err := parseCommand(invocation{Root: args[0]}, args[1:]); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

// The reference uses one synopsis per line, quoted examples, optional
// brackets and alternatives. Never execute the examples as shell scripts.
var exampleWord = regexp.MustCompile(`"[^"]*"|'[^']*'|[^\s\[\]]+`)
var inlineCommand = regexp.MustCompile("`(connie [^`]+)`")

var aliasMention = regexp.MustCompile("`([a-z][a-z-]*)` alias")
var routerOption = regexp.MustCompile("(?i)optional `(--[a-z-]+)` .*authenticated router subject")

func checkExample(example string, complete bool, seen map[string]bool) error {
	words := exampleWord.FindAllString(example, -1)
	args := slices.DeleteFunc(words[1:], func(word string) bool {
		return word == "|"
	})
	args = normalizeJSON(args)
	if len(args) == 0 || args[0] == "--json" {
		return fmt.Errorf("missing command")
	}
	root, args := args[0], args[1:]
	names := []string{root}
	if commandRoots[root] {
		if len(args) > 1 && args[0] == "--json" && !strings.HasPrefix(args[1], "-") {
			args = slices.Clone(args)
			args[0], args[1] = args[1], args[0]
		}
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			if root != "daemon" {
				return fmt.Errorf("missing subcommand for %s", root)
			}
			names = []string{"daemon run"}
		} else {
			names, args = strings.Split(args[0], "|"), args[1:]
			for i := range names {
				names[i] = root + " " + names[i]
			}
		}
	}
	for _, name := range names {
		spec, ok := commandSpecs[name]
		switch name {
		case "logs":
			// Substitute only the placeholders used in the two references.
			values := slices.Clone(args)
			for i := 1; i < len(values); i++ {
				switch {
				case values[i-1] == "--tail" && (values[i] == "N" || values[i] == "0..100000"):
					values[i] = "100"
				case values[i-1] == "--component" && values[i] == "all|server|daemon":
					values[i] = "all"
				}
			}
			if _, valid := parseLogs(values); !valid {
				return fmt.Errorf("logs: invalid arguments %v", args)
			}
		case "version":
			if len(args) != 0 && !versionJSON(args) {
				return fmt.Errorf("version: invalid arguments %v", args)
			}
		default:
			if !ok {
				return fmt.Errorf("unknown command %q", name)
			}
			if complete || len(args) > 0 {
				_, pos, err := spec.parse(args)
				if err != nil {
					return fmt.Errorf("%s: invalid options or positional arguments %v", name, args)
				}
				if name == "report" {
					for _, kind := range strings.Split(strings.Trim(pos[0], "<>"), "|") {
						if !serverapi.ValidReportKind(kind) {
							return fmt.Errorf("unknown report kind %q", kind)
						}
					}
				}
			}
		}
		if complete && seen != nil {
			seen[name] = true
		}
	}
	return nil
}

func checkReference(source, body string, seen map[string]bool) []string {
	var issues []string
	fenced, shell := false, false
	for index, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
			shell = fenced && slices.Contains([]string{"", "sh", "bash", "shell"}, strings.TrimSpace(line[3:]))
			continue
		}
		check := func(example string, complete bool) {
			if err := checkExample(example, complete, seen); err != nil {
				issues = append(issues, fmt.Sprintf("%s:%d: %v", source, index+1, err))
			}
		}
		if fenced {
			if shell && line != "" && !strings.HasPrefix(line, "#") {
				if !strings.HasPrefix(line, "connie ") {
					issues = append(issues, fmt.Sprintf("%s:%d: expected connie command: %s", source, index+1, line))
					continue
				}
				check(line, true)
			}
			continue
		}
		for _, match := range inlineCommand.FindAllStringSubmatch(line, -1) {
			check(match[1], false)
		}
		for _, match := range aliasMention.FindAllStringSubmatch(line, -1) {
			if _, ok := commandRoots[match[1]]; !ok {
				issues = append(issues, fmt.Sprintf("%s:%d: unknown alias %s", source, index+1, match[1]))
			}
		}
		if match := routerOption.FindStringSubmatch(line); match != nil {
			check("connie send "+match[1]+" FROM", false)
		}
		// PR #83 corrected blanket advice outside the command examples.
		if strings.Contains(line, "Pass `--session CS_ID` to subsequent commands") {
			issues = append(issues, fmt.Sprintf("%s:%d: blanket --session guidance includes send", source, index+1))
		}
	}
	return issues
}

func TestCollabSkillSpec(t *testing.T) {
	seen := map[string]bool{}
	for _, issue := range checkReference("skills/collab/SKILL.md", string(skills.Collab), seen) {
		t.Error(issue)
	}
	for _, ref := range []string{"instance", "router", "worker"} {
		data, ok := skills.Guide(ref)
		if !ok {
			t.Fatalf("missing embedded reference %q", ref)
		}
		for _, issue := range checkReference("skills/collab/references/"+ref+".md", string(data), seen) {
			t.Error(issue)
		}
	}
	for name := range commandSpecs {
		if name != "daemon run" && !seen[name] {
			t.Errorf("missing code example for %q", name)
		}
	}
	for _, name := range []string{"logs", "version"} {
		if !seen[name] {
			t.Errorf("missing skill code example for %q", name)
		}
	}
}

func TestCLIReferenceSpec(t *testing.T) {
	paths, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no Markdown files found in docs")
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, issue := range checkReference(path, string(data), nil) {
			t.Error(issue)
		}
	}
}

func TestReferenceDetectsDrift(t *testing.T) {
	for _, line := range []string{
		"The legacy `ask-router` alias sends a message without a reference.",
		"Optional `--from` must exactly match the authenticated Router subject (the space ID), which is also the default.",
		"Pass `--session CS_ID` to subsequent commands unless `CONNIE_SESSION_ID` is set.",
		"Send a message with `connie send --session CS_ID --text TEXT`.",
	} {
		if issues := checkReference("skill", line, nil); len(issues) != 1 {
			t.Errorf("expected stale guidance for %q, got %v", line, issues)
		}
	}
	for _, example := range []string{
		`connie send --text "Message for the Router" --session CS_ID --json`,
		"connie send [--space SPACE_ID] --worker WORKER_ID --text TEXT [--from FROM] --json",
		"connie ask-router --text TEXT", "connie collab start --goal TEXT",
		"connie daemon start|removed|status", "connie logs --unknown=1",
		"connie skill show --reference", "connie skill show --force",
		"connie logs --tail", "connie logs --follow --follow", "connie logs unexpected",
		"connie --json claim --", "connie approvals --json approve --",
		"connie report removed --session CS_ID", "connie status [--unknown]",
		"connie send --target=router --session=CS_ID", "connie version --json --json",
	} {
		issues := checkReference("skill", "```sh\n"+example+"\n```", map[string]bool{})
		if len(issues) != 1 || !strings.Contains(issues[0], "skill:2:") {
			t.Errorf("expected drift on line 2 for %q, got %v", example, issues)
		}
	}
}

func TestValidReferenceSyntax(t *testing.T) {
	for _, example := range []string{
		"connie skill show", "connie skill --json show --reference=worker",
		"connie logs -tail=20 --component server --follow",
		"connie --json claim -- TASK_ID",
		"connie approvals --json approve -- SPAWN_ID",
	} {
		if err := checkExample(example, true, nil); err != nil {
			t.Errorf("%s: %v", example, err)
		}
	}
}

func TestCollabStartProjectNameFlag(t *testing.T) {
	spec := commandSpecs["collab start"]
	v, _, err := spec.parse([]string{"--project-name", "Project name", "--name", "Member name"})
	if err != nil || v["project-name"] != "Project name" || v["name"] != "Member name" {
		t.Fatalf("project and member name flags: %v, %v", v, err)
	}
	if _, _, err := spec.parse([]string{"--goal", "Old project name"}); err == nil {
		t.Fatal("collab start accepted the old project name flag")
	}
}

func TestParseCommand(t *testing.T) {
	for _, tc := range []struct {
		root       string
		args       []string
		name, role string
		options    map[string]string
		positional []string
	}{
		{"status", []string{"--worker", "id", "--watch", "--json"}, "status", "", map[string]string{"worker": "id", "watch": "true"}, nil},
		{"daemon", []string{"--mock"}, "daemon run", "", map[string]string{"mock": "true"}, nil},
		{"daemon", []string{"--json", "status"}, "daemon status", "", map[string]string{}, nil},
		{"collab", []string{"start", "--project-name", "Project", "--name", "Member", "--tool", "codex"}, "collab start", "worker",
			map[string]string{"project-name": "Project", "name": "Member", "tool": "codex"}, nil},
		{"claim", []string{"task-1", "--session", "cs_test", "--request-id", "stable"}, "claim", "worker",
			map[string]string{"session": "cs_test", "request-id": "stable"}, []string{"task-1"}},
		{"report", []string{"result", "--task", "task-1", "--outcome", "failed", "--summary", "details"}, "report", "worker",
			map[string]string{"task": "task-1", "outcome": "failed", "summary": "details"}, []string{"result"}},
		{"artifact", []string{"add", "--session", "cs_test", "result.txt"}, "artifact add", "worker",
			map[string]string{"session": "cs_test"}, []string{"result.txt"}},
		{"context", []string{"--watch", "--session", "cs_test"}, "context", "worker", map[string]string{"watch": "true", "session": "cs_test"}, nil},
		{"collab", []string{"log", "--after", "1"}, "collab log", "router", map[string]string{"after": "1"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCommand(invocation{Root: tc.root}, tc.args)
			if err != nil || got.Name != tc.name || got.Role != tc.role || got.JSON != slices.Contains(tc.args, "--json") || !maps.Equal(got.Options, tc.options) || !slices.Equal(got.Positional, tc.positional) {
				t.Fatalf("parsed = %+v, err = %v", got, err)
			}
		})
	}
}
