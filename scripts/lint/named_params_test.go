package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNamedParams(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sample_darwin.go")
	source := `//go:build darwin

package sample

import "context"

func declared(string, int) {}
type service struct{}
func (svc service) method(context.Context) {}
type API interface { Call(string) (string, error) }
type callback func(...int)
var handler = func(value, _ string) (string, error) { return value, nil }
var visit = func(string) {}
type visitor func(visit func(string))
`
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkNamedParams(root, nil)
	if err == nil {
		t.Fatal("expected anonymous and blank parameters to fail")
	}
	for _, want := range []string{
		"violations (8)",
		"sample_darwin.go:7:15: declared: parameter 1 is anonymous",
		"declared: parameter 2 is anonymous",
		"method: parameter 1 is anonymous",
		"Call: parameter 1 is anonymous",
		"callback: parameter 1 is anonymous",
		"function literal: parameter 2 uses the blank identifier _",
		"function literal: parameter 1 is anonymous",
		"visit: parameter 1 is anonymous",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}

	named := strings.NewReplacer(
		"declared(string, int)", "declared(text string, count int)",
		"method(context.Context)", "method(ctx context.Context)",
		"Call(string)", "Call(text string)",
		"func(...int)", "func(values ...int)",
		"value, _ string", "value, fallback string",
		"func(string)", "func(text string)",
	).Replace(source)
	if err := os.WriteFile(path, []byte(named), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkNamedParams(root, nil); err != nil {
		t.Fatal(err)
	}
}
