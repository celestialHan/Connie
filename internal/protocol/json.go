// Package protocol defines the shared wire representation used by the CLI, Daemon and Server.
package protocol

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"connie/internal/infra/jsonx"
)

// JSONBytes serializes validated protocol values without HTML escaping or a
// trailing newline. Persisted request hashes depend on this byte representation.
func JSONBytes(v any) []byte {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	raw := strings.TrimSuffix(b.String(), "\n")
	if !strings.Contains(raw, `\u202`) {
		return []byte(raw)
	}
	// JSON permits literal line separators. Remove encoding/json's extra
	// escaping so a valid envelope near the wire limit does not grow.
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			switch {
			case strings.HasPrefix(raw[i:], `\u2028`):
				out = utf8.AppendRune(out, '\u2028')
				i += 5
				continue
			case strings.HasPrefix(raw[i:], `\u2029`):
				out = utf8.AppendRune(out, '\u2029')
				i += 5
				continue
			default:
				out = append(out, raw[i])
				i++
			}
		}
		out = append(out, raw[i])
	}
	return out
}

// MaxSafeInteger is the largest safe integer for JavaScript clients.
const MaxSafeInteger = 1<<53 - 1

var digest = regexp.MustCompile("^[0-9a-f]{64}$")

// DecodeJSON restricts protocol numbers to unsigned decimal integers.
// Int64 rejects fractions and exponents, but accepts negative zero.
func DecodeJSON(raw []byte) (any, error) {
	return jsonx.Decode(raw, func(n json.Number) bool {
		i, err := n.Int64()
		return err == nil && i <= MaxSafeInteger && n[0] != '-'
	})
}

func EqualJSON(a, b any) bool {
	return bytes.Equal(JSONBytes(a), JSONBytes(b))
}

func ValidID(v any) bool {
	s, ok := v.(string)
	return ok && len(s) > 0 && len(s) <= 1024 && utf8.ValidString(s)
}

func ValidHash(v any) bool {
	s, ok := v.(string)
	return ok && digest.MatchString(s)
}
