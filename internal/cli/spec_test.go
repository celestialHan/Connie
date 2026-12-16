package cli

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"connie/skills"
)

// The reference uses one synopsis per line, quoted examples, optional
// brackets and alternatives. Never execute the examples as shell scripts.
var exampleWord = regexp.MustCompile(`"[^"]*"|'[^']*'|[^\s\[\]]+`)
var inlineCommand = regexp.MustCompile("`(connie [^`]+)`")

func checkExample(example string, complete bool, seen map[string]bool) error {
	words := exampleWord.FindAllString(example, -1)
	args := slices.DeleteFunc(words[1:], func(word string) bool {
		return word == "|"
	})
	// Move the global flag past the command words before parsing options.
	if len(args) > 0 && args[0] == "--json" {
		args = append(args[1:], "--json")
	}
	if len(args) == 0 || args[0] == "--json" {
		return fmt.Errorf("missing command")
	}
	root, args := args[0], args[1:]
	names := []string{root}
	if nativeRoots[root] {
		if len(args) > 0 && args[0] == "--json" {
			args = append(args[1:], "--json")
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
		spec, ok := nativeCommands[name]
		switch name {
		case "logs":
			flags := new(logOptions).flags()
			for _, arg := range args {
				if strings.HasPrefix(arg, "-") {
					key, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
					if flags.Lookup(key) == nil {
						return fmt.Errorf("logs: unknown option %s", arg)
					}
				}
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
						if !validReportKind(kind) {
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
	for name := range nativeCommands {
		if name != "daemon run" && !seen[name] {
			t.Errorf("missing skill code example for %q", name)
		}
	}
	for _, name := range []string{"logs", "version"} {
		if !seen[name] {
			t.Errorf("missing skill code example for %q", name)
		}
	}
}

func TestCLIReferenceSpec(t *testing.T) {
	const path = "../../docs/technical-design/cli.md"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body, _, _ := strings.Cut(string(data), "## 未决事项")
	for _, issue := range checkReference(path, body, nil) {
		t.Error(issue)
	}
	// Command tables omit the executable and put the synopsis in the
	// first code span, sometimes after a column describing the task.
	inTable, count := false, 0
	for index, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "|") {
			inTable = false
		} else if strings.Contains(line, "| 命令和选项 |") || strings.Contains(line, "| 命令和其他选项 |") {
			inTable = true
		} else if inTable {
			_, rest, ok := strings.Cut(line, "`")
			if !ok {
				continue
			}
			synopsis, _, _ := strings.Cut(rest, "`")
			count++
			if err := checkExample("connie "+strings.ReplaceAll(synopsis, `\|`, "|"), false, nil); err != nil {
				t.Errorf("%s:%d: %v", path, index+1, err)
			}
		}
	}
	if count == 0 {
		t.Fatal("no CLI command tables found")
	}
}

func TestReferenceDetectsDrift(t *testing.T) {
	for _, line := range []string{
		"Pass `--session CS_ID` to subsequent commands unless `CONNIE_SESSION_ID` is set.",
		"Send a message with `connie send --session CS_ID --text TEXT`.",
	} {
		if issues := checkReference("skill", line, nil); len(issues) != 1 {
			t.Errorf("expected stale session guidance for %q, got %v", line, issues)
		}
	}
	for _, example := range []string{
		`connie send --text "Message for the Router" --session CS_ID --json`,
		"connie send [--space SPACE_ID] --worker WORKER_ID --text TEXT [--from FROM] --json",
		"connie ask-router --text TEXT", "connie collab start --goal TEXT",
		"connie daemon start|removed|status", "connie logs --unknown=1",
		"connie report removed --session CS_ID", "connie status [--unknown]",
		"connie send --target=router --session=CS_ID", "connie version --json --json",
	} {
		issues := checkReference("skill", "```sh\n"+example+"\n```", map[string]bool{})
		if len(issues) != 1 || !strings.Contains(issues[0], "skill:2:") {
			t.Errorf("expected drift on line 2 for %q, got %v", example, issues)
		}
	}
}
