package skills

import (
	"embed"
	"strings"
)

//go:embed collab/SKILL.md
var Collab []byte

//go:embed collab/references/*.md
var references embed.FS

// Guide returns the bundled text by default. References stay in the binary
// so existing sessions can consult them without access to the skill directory.
func Guide(reference string) ([]byte, bool) {
	if reference == "" {
		return Collab, true
	}
	data, err := references.ReadFile("collab/references/" + reference + ".md")
	return data, err == nil
}

// WorkerGuide keeps unrelated CLI administration and Router commands out of
// controlled Worker turns.
func WorkerGuide() string {
	guide, _, _ := strings.Cut(string(Collab), "<!-- end of managed worker guide -->")
	return guide
}
