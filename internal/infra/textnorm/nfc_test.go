package textnorm

import (
	"strings"
	"testing"
)

func TestNFCPreservesStoredNames(t *testing.T) {
	for input, want := range map[string]string{
		// Unicode 16 composition and Unicode 17 combining class.
		"\U000105D2\u0307":  "\U000105C9",
		"x\u0315\U0001E6E3": "x\U0001E6E3\u0315",
		// Do not insert joiners or discard an explicit joiner.
		"a" + strings.Repeat("\u0315", 31) + "\u0300": "à" + strings.Repeat("\u0315", 31),
		"a\u034F\u0301": "a\u034F\u0301",
	} {
		if got := NFC(input); got != want || NFC(got) != got {
			t.Errorf("NFC(%q) = %q, want %q", input, got, want)
		}
	}
}
