package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const fileLimitsPath = ".github/lint/file-limits.json"

var generatedGoHeaderPattern = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

type fileLimitsConfig struct {
	GoMaxLines     int            `json:"go_max_lines"`
	GoTestMaxLines int            `json:"go_test_max_lines"`
	Ratchet        map[string]int `json:"ratchet"`
}

func loadFileLimits(root string) (fileLimitsConfig, error) {
	file, err := os.Open(filepath.Join(root, fileLimitsPath))
	if err != nil {
		return fileLimitsConfig{}, err
	}
	defer file.Close()
	var config fileLimitsConfig
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return fileLimitsConfig{}, fmt.Errorf("%s: %w", fileLimitsPath, err)
	}
	if config.GoMaxLines <= 0 || config.GoTestMaxLines <= 0 {
		return fileLimitsConfig{}, fmt.Errorf("%s: go_max_lines and go_test_max_lines must be positive", fileLimitsPath)
	}
	return config, nil
}

func checkGoFileLimits(root string, localDirs []string, config fileLimitsConfig) error {
	if config.GoMaxLines <= 0 || config.GoTestMaxLines <= 0 {
		return fmt.Errorf("%s: go_max_lines and go_test_max_lines must be positive", fileLimitsPath)
	}
	var diagnostics []string
	seenRatchet := make(map[string]bool, len(config.Ratchet))
	err := fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && (path == ".git" || slices.Contains(localDirs, path)) {
			return fs.SkipDir
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".go" {
			return nil
		}
		source, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		slashPath := filepath.ToSlash(path)
		if isGeneratedGoFile(source) {
			return nil
		}
		lines := bytes.Count(source, []byte("\n"))
		defaultLimit := config.GoMaxLines
		kind := "Go file"
		if strings.HasSuffix(slashPath, "_test.go") {
			defaultLimit = config.GoTestMaxLines
			kind = "Go test file"
		}
		if pinned, ok := config.Ratchet[slashPath]; ok {
			seenRatchet[slashPath] = true
			if msg := checkRatchetEntry(slashPath, lines, pinned, defaultLimit); msg != "" {
				diagnostics = append(diagnostics, msg)
			}
			return nil
		}
		if lines > defaultLimit {
			diagnostics = append(diagnostics, fmt.Sprintf("%s: %d lines exceeds %s limit %d", slashPath, lines, kind, defaultLimit))
		}
		return nil
	})
	if err != nil {
		return err
	}
	diagnostics = append(diagnostics, staleRatchetDiagnostics(config.Ratchet, seenRatchet)...)
	if len(diagnostics) > 0 {
		return fmt.Errorf("Go file length violations (%d):\n%s", len(diagnostics), strings.Join(diagnostics, "\n"))
	}
	return nil
}

func checkRatchetEntry(path string, lines, pinned, defaultLimit int) string {
	switch {
	case pinned <= defaultLimit:
		return fmt.Sprintf("%s: ratchet %d is at or below default limit %d; remove it from %s", path, pinned, defaultLimit, fileLimitsPath)
	case lines > pinned:
		return fmt.Sprintf("%s: %d lines exceeds ratchet limit %d (default %d)", path, lines, pinned, defaultLimit)
	case lines < pinned && lines <= defaultLimit:
		return fmt.Sprintf("%s: %d lines is now within default limit %d (ratchet %d); remove it from %s", path, lines, defaultLimit, pinned, fileLimitsPath)
	case lines < pinned:
		return fmt.Sprintf("%s: %d lines is below ratchet limit %d; lower ratchet in %s to %d", path, lines, pinned, fileLimitsPath, lines)
	default:
		return ""
	}
}

func staleRatchetDiagnostics(ratchet map[string]int, seen map[string]bool) []string {
	var stale []string
	for path := range ratchet {
		if !seen[path] {
			stale = append(stale, path)
		}
	}
	sort.Strings(stale)
	diagnostics := make([]string, 0, len(stale))
	for _, path := range stale {
		diagnostics = append(diagnostics, fmt.Sprintf("%s: listed in %s ratchet but file is missing or generated; remove it", path, fileLimitsPath))
	}
	return diagnostics
}

func isGeneratedGoFile(source []byte) bool {
	inBlockComment := false
	for raw := range bytes.SplitSeq(source, []byte("\n")) {
		line := strings.TrimRight(string(raw), "\r")
		trimmed := strings.TrimSpace(line)
		if inBlockComment {
			if _, after, found := strings.Cut(trimmed, "*/"); found {
				inBlockComment = false
				trimmed = strings.TrimSpace(after)
			} else {
				continue
			}
		}
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "/*") {
			if _, after, found := strings.Cut(trimmed[2:], "*/"); found {
				if strings.TrimSpace(after) == "" {
					continue
				}
				return false
			}
			inBlockComment = true
			continue
		}
		if strings.HasPrefix(line, "//") {
			if generatedGoHeaderPattern.MatchString(line) {
				return true
			}
			continue
		}
		return false
	}
	return false
}
