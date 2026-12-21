package protocol

import "testing"

func TestJSONBytesPreservesLiteralSeparatorsAndEscapes(t *testing.T) {
	input := []any{"<&>", "a\u2028b\u2029c", "\\u2028", "a\nb", int64(123)}
	const want = "[\"<&>\",\"a\u2028b\u2029c\",\"\\\\u2028\",\"a\\nb\",123]"
	if got := string(JSONBytes(input)); got != want {
		t.Fatalf("encoded %q, want %q", got, want)
	}
}

func TestStrictRawJSON(t *testing.T) {
	bad := []string{
		"\xef\xbb\xbf{}", "\"\xff\"", `{"id":1,"\u0069d":2}`,
		`{"nested":[{"x":1,"x":2}]}`, `"\ud800"`, `"\udc00"`,
		`"\ud800\u0041"`, `"\udc00\ud800"`, `"\ud800\\udc00"`,
		"-0", "-1", "1.0", "1e0", "1E+1", "01", "9007199254740992", "{} []",
	}
	for _, raw := range bad {
		if _, err := DecodeJSON([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{`"\ud83e\uddea"`, `"\\ud800"`, `"�"`, "0", "9007199254740991"} {
		if _, err := DecodeJSON([]byte(raw)); err != nil {
			t.Errorf("rejected %q: %v", raw, err)
		}
	}
}
