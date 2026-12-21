// Package prompt assembles the instructions Connie sends to agents at runtime.
package prompt

import (
	"embed"
	"strings"
)

//go:embed common.md router.md controlled-worker.md cooperative-worker.md deliveries.md
var files embed.FS

var instructions = loadInstructions()

// Each level-two heading names a block. All keys come from Connie itself,
// never from an inbox item, tool argument or CLI flag.
func loadInstructions() map[string]string {
	entries, err := files.ReadDir(".")
	if err != nil {
		panic(err)
	}
	blocks := make(map[string]string)
	for _, entry := range entries {
		body, err := files.ReadFile(entry.Name())
		if err != nil {
			panic(err)
		}
		prefix := strings.TrimSuffix(entry.Name(), ".md") + "."
		content, ok := strings.CutPrefix(strings.ReplaceAll(string(body), "\r\n", "\n"), "## ")
		if !ok {
			panic("missing instruction heading: " + entry.Name())
		}
		for section := range strings.SplitSeq(content, "\n## ") {
			name, text, _ := strings.Cut(section, "\n")
			key := prefix + strings.TrimSpace(name)
			text = strings.TrimSpace(text)
			if key == prefix || text == "" || blocks[key] != "" {
				panic("invalid or duplicate instruction: " + key)
			}
			blocks[key] = text
		}
	}
	return blocks
}

// Instruction selects a fixed section by filename and heading.
func Instruction(key string) string {
	text, ok := instructions[key]
	if !ok {
		panic("missing embedded instruction: " + key)
	}
	return text
}
