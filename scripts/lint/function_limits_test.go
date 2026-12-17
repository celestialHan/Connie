package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFunctionLimits(t *testing.T) {
	const method = "func (s *S) work(\n\tx int,\n) {\n//line other.go:500\n\n\tprintln(x)\n}\n"
	for _, tc := range []struct {
		name, source string
		limit        int
		want         string
	}{
		{"exact", method, 7, ""},
		{"growth", method, 6, "work has 7 lines, exceeds ratchet limit 6"},
		{"shrink", method, 8, "lower work ratchet from 8 to 7"},
		{"renamed", "func done() {}", 7, "remove stale function ratchet"},
		{"ambiguous", method + "func (t T) work() {}", 7, "ambiguous function ratchet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			source := []byte("package p\n" + tc.source)
			if err := os.WriteFile(filepath.Join(root, "p.go"), source, 0600); err != nil {
				t.Fatal(err)
			}
			err := checkFunctionLimits(root, []functionLimit{{"p.go", "work", tc.limit}})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
