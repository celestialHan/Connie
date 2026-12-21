package protocol

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"connie/internal/infra/textnorm"
)

// NormalizeDisplayName applies the collaboration contract for project and member names.
func NormalizeDisplayName(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || !utf8.ValidString(s) {
		return "", false
	}
	s = strings.Trim(textnorm.NFC(s), " ")
	if len(s) > 256 || utf8.RuneCountInString(s) > 64 || s == "" {
		return "", false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && !strings.ContainsRune(" -_.·()", r) {
			return "", false
		}
	}
	return s, true
}
