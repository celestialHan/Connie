package server

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestRunRequiresSeparateMessageAttachmentsDirectory(t *testing.T) {
	t.Setenv("CONNIE_MANAGED_INSTANCE", "")
	root := t.TempDir()
	artifacts := filepath.Join(root, "artifacts")
	config := filepath.Join(root, "config.json")
	raw, err := os.ReadFile("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	args := []string{"--listen", "missing-port", "--db", filepath.Join(root, "server.db"),
		"--artifacts", artifacts, "--config", config}
	if reason := run(args, logger, Workbench{}); reason != "arguments" {
		t.Fatalf("missing message-attachments: %q", reason)
	}
	aliased := root + "/./artifacts"
	if reason := run(append(args, "--message-attachments", aliased), logger, Workbench{}); reason != "server_open" {
		t.Fatalf("identical storage directories: %q", reason)
	}
}
