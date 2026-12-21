package jsonx

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodePreservesNumbers(t *testing.T) {
	v, err := Decode([]byte(`{"data":[-1,1.50,2e3]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	data := List(v.(Object), "data")
	if len(data) != 3 || data[0] != json.Number("-1") || data[1] != json.Number("1.50") || data[2] != json.Number("2e3") {
		t.Fatalf("unexpected numbers: %#v", data)
	}
}

func TestDecodeChecksNestedValues(t *testing.T) {
	for _, raw := range []string{
		`{"a":[{"k":1,"\u006b":2}]}`, `["\ud800"]`, "{} []",
		strings.Repeat("[", 17) + "1" + strings.Repeat("]", 17),
	} {
		if _, err := Decode([]byte(raw), nil); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
