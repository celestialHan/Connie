package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTransitionExplicitSelection(t *testing.T) {
	for _, test := range []struct {
		name   string
		args   []string
		want   []string
		root   string
		reason string
	}{
		{"explicit", []string{"--json", "--daemon-runtime=node", "--legacy-root", "/package", "--mock"}, []string{"--json", "--mock"}, "/package", ""},
		{"missing", nil, nil, "", "transition_runtime_required"},
		{"duplicate", []string{"--daemon-runtime=node", "--daemon-runtime=node"}, nil, "", "invalid_options"},
		{"empty", []string{"--legacy-root="}, nil, "", "invalid_options"},
		{"delimiter", []string{"--", "--daemon-runtime=node", "--legacy-root=/package"}, nil, "", "transition_runtime_required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, root, reason := transitionArgs(test.args)
			if test.reason == "" && !reflect.DeepEqual(got, test.want) || root != test.root || reason != test.reason {
				t.Fatalf("arguments = %v, root = %q, reason = %q", got, root, reason)
			}
		})
	}
}

func TestTransitionEntryTrust(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(root, "local")
	if err := os.Mkdir(local, 0700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(local, "stage-a-transition.mjs")
	if err := os.WriteFile(entry, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := transitionEntry(root); err != nil || got != entry {
		t.Fatalf("transition entry = %q, %v", got, err)
	}
	link := filepath.Join(t.TempDir(), "package")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := transitionEntry(link); err == nil {
		t.Fatal("allowed a symlinked package")
	}
	if err := os.Chmod(local, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := transitionEntry(root); err == nil {
		t.Fatal("allowed a writable package directory")
	}
}
