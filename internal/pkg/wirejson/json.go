package wirejson

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const MaxSafe = 9007199254740991

type Object map[string]any

func Str(o Object, k string) string { s, _ := o[k].(string); return s }
func Obj(o Object, k string) Object { v, _ := o[k].(Object); return v }
func Num(o Object, k string) int64  { n, _ := o[k].(json.Number).Int64(); return n }
func List(o Object, k string) []any { v, _ := o[k].([]any); return v }
func Has(o Object, k string) bool   { _, ok := o[k]; return ok }

var ErrJSON = errors.New("invalid JSON")
var unsigned = regexp.MustCompile("^(0|[1-9][0-9]*)$")
var digest = regexp.MustCompile("^[0-9a-f]{64}$")

// encoding/json replaces unpaired surrogates. Check string escapes before
// tokenization, while preserving valid pairs and literal replacement characters.
func validScalars(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	inString := false
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			inString = !inString
		case inString && b[i] == '\\':
			i++
			if i >= len(b) {
				return false
			}
			if b[i] != 'u' {
				continue
			}
			code := func(start int) uint64 {
				if start+4 > len(b) {
					return 0
				}
				n, _ := strconv.ParseUint(string(b[start:start+4]), 16, 16)
				return n
			}
			n := code(i + 1)
			i += 4
			if n >= 0xdc00 && n <= 0xdfff {
				return false
			}
			if n >= 0xd800 && n <= 0xdbff {
				if i+6 >= len(b) || b[i+1] != '\\' || b[i+2] != 'u' {
					return false
				}
				m := code(i + 3)
				if m < 0xdc00 || m > 0xdfff {
					return false
				}
				i += 6
			}
		}
	}
	return true
}

func Decode(b []byte) (any, error) {
	return DecodeJSON(b, true)
}

func DecodeJSON(b []byte, canonicalNumbers bool) (any, error) {
	if !validScalars(b) {
		return nil, ErrJSON
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := tokenValue(d, 0, canonicalNumbers)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrJSON
	}
	return v, nil
}

func tokenValue(d *json.Decoder, depth int, canonicalNumbers bool) (any, error) {
	if depth > 16 {
		return nil, ErrJSON
	}
	t, err := d.Token()
	if err != nil {
		return nil, ErrJSON
	}
	switch t {
	case json.Delim('{'):
		o := Object{}
		for d.More() {
			key, err := d.Token()
			k, ok := key.(string)
			if err != nil || !ok || Has(o, k) {
				return nil, ErrJSON
			}
			v, err := tokenValue(d, depth+1, canonicalNumbers)
			if err != nil {
				return nil, err
			}
			o[k] = v
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, ErrJSON
		}
		return o, nil
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, err := tokenValue(d, depth+1, canonicalNumbers)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, ErrJSON
		}
		return a, nil
	}
	if n, ok := t.(json.Number); ok && canonicalNumbers {
		i, err := n.Int64()
		if err != nil || i > MaxSafe || !unsigned.MatchString(string(n)) {
			return nil, ErrJSON
		}
	}
	return t, nil
}

type Rule func(value any) bool

func Shape(v any, required, optional map[string]Rule) bool {
	o, ok := v.(Object)
	if !ok {
		return false
	}
	for k := range required {
		if !Has(o, k) {
			return false
		}
	}
	for k, value := range o {
		r := required[k]
		if r == nil {
			r = optional[k]
		}
		if r == nil || !r(value) {
			return false
		}
	}
	return true
}
func Text(v any) bool { s, ok := v.(string); return ok && s != "" }
func ID(v any) bool {
	s, ok := v.(string)
	return ok && len(s) > 0 && len(s) <= 1024 && utf8.ValidString(s)
}
func Hash(v any) bool    { s, ok := v.(string); return ok && digest.MatchString(s) }
func Boolean(v any) bool { _, ok := v.(bool); return ok }
func Enum(options ...string) Rule {
	return func(v any) bool {
		for _, s := range options {
			if s == v {
				return true
			}
		}
		return false
	}
}
func Integer(min, max int64) Rule {
	return func(v any) bool {
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		i, err := n.Int64()
		return err == nil && i >= min && i <= max
	}
}
func Array(item Rule) Rule {
	return func(v any) bool {
		a, ok := v.([]any)
		if !ok {
			return false
		}
		for _, x := range a {
			if !item(x) {
				return false
			}
		}
		return true
	}
}
func Canonical(w io.Writer, v any) {
	switch x := v.(type) {
	case string:
		fmt.Fprintf(w, "s%d:%s", len(x), x)
	case []any:
		fmt.Fprintf(w, "a%d:", len(x))
		for _, item := range x {
			Canonical(w, item)
		}
	default:
		panic("invalid canonical projection")
	}
}
func CanonicalHash(v []any) string {
	h := sha256.New()
	Canonical(h, v)
	return hex.EncodeToString(h.Sum(nil))
}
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
func Same(a, b any) bool { return bytes.Equal(JSONBytes(a), JSONBytes(b)) }
func CollabSpawnBinding(spawn, space, daemon, role, cwd, tool, reason string, expires int64) string {
	sum := sha256.Sum256(JSONBytes([]any{spawn, space, daemon, role, cwd, tool, reason, expires}))
	return hex.EncodeToString(sum[:])
}

func Unsigned(s string) bool { return unsigned.MatchString(s) }
