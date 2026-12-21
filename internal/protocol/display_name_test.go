package protocol

import (
	"strings"
	"testing"
)

func TestNormalizeDisplayName(t *testing.T) {
	for input, expected := range map[string]string{
		"  Cafe\u0301 · 项目  ":              "Café · 项目",
		"각":                              "각",
		"a\u0315\u0300":                    "à\u0315",
		strings.Repeat("e\u0301", 64):      strings.Repeat("é", 64),
		"a" + strings.Repeat("\u0301", 40): "á" + strings.Repeat("\u0301", 39),
		"\u0344":                           "\u0308\u0301",
	} {
		if actual, valid := NormalizeDisplayName(input); !valid || actual != expected {
			t.Errorf("%q: got %q (%v), want %q", input, actual, valid, expected)
		}
	}
	for _, input := range []any{nil, 123, "  ", "\xff", "a/b", "a\tb", strings.Repeat("字", 65)} {
		if _, valid := NormalizeDisplayName(input); valid {
			t.Errorf("accepted invalid name %v", input)
		}
	}
}
