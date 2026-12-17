package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const rulesPath = ".github/lint/repository.json"
const agentsFilename = "AGENTS.md"

type entries struct {
	Files []string `json:"files"`
	Dirs  []string `json:"dirs"`
}

type repositoryRules struct {
	Root              entries            `json:"root"`
	Managed           map[string]entries `json:"managed"`
	LocalIgnoredDirs  []string           `json:"local_ignored_dirs"`
	LocalIgnoredFiles []string           `json:"local_ignored_files"`
}

func main() {
	root := "."
	if len(os.Args) == 2 {
		root = os.Args[1]
	} else if len(os.Args) > 2 {
		fmt.Fprintln(os.Stderr, "usage: repository-lint [repository-root]")
		os.Exit(2)
	}
	if err := run(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Repository structure OK")
	fmt.Println("Go parameter naming OK (0 violations)")
	fmt.Println("Go import boundaries OK")
	fmt.Println("Go file limits OK (0 violations)")
	fmt.Println("Go function limits OK (0 violations)")
}

func run(root string) error {
	file, err := os.Open(filepath.Join(root, rulesPath))
	if err != nil {
		return err
	}
	defer file.Close()
	var rules repositoryRules
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rules); err != nil {
		return fmt.Errorf("%s: %w", rulesPath, err)
	}
	if err := checkRepository(root, rules); err != nil {
		return err
	}
	if err := checkNamedParams(root, rules.LocalIgnoredDirs); err != nil {
		return err
	}
	if err := checkImportBoundaries(root); err != nil {
		return err
	}
	limits, err := loadFileLimits(root)
	if err != nil {
		return err
	}
	if err := checkGoFileLimits(root, rules.LocalIgnoredDirs, limits); err != nil {
		return err
	}
	return checkFunctionLimits(root, functionLimits)
}

func localOnly(name string, patterns []string) bool {
	for _, pattern := range patterns {
		if matched, _ := filepath.Match(pattern, name); matched {
			return true
		}
	}
	return false
}

func checkRepository(root string, rules repositoryRules) error {
	if err := checkAllowedFilenames(".", rules.Root.Files); err != nil {
		return err
	}
	for directory, allowed := range rules.Managed {
		if err := checkAllowedFilenames(directory, allowed.Files); err != nil {
			return err
		}
	}
	if err := checkDirectory(root, ".", rules.Root, rules); err != nil {
		return err
	}
	output, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return fmt.Errorf("git ls-files: %w", err)
	}
	for path := range strings.SplitSeq(string(output), "\x00") {
		name, _, nested := strings.Cut(path, "/")
		for _, directory := range rules.LocalIgnoredDirs {
			if path == directory || strings.HasPrefix(path, directory+"/") {
				return fmt.Errorf("%q is tracked by Git; %q is local-only in %s", path, directory, rulesPath)
			}
		}
		if !nested && localOnly(name, rules.LocalIgnoredFiles) {
			return fmt.Errorf("%q is tracked by Git; it matches local_ignored_files in %s", path, rulesPath)
		}
	}
	return nil
}

func wrongAgentsFilename(name string) bool {
	return name != agentsFilename && strings.EqualFold(name, agentsFilename)
}

func checkAllowedFilenames(directory string, names []string) error {
	for _, name := range names {
		if wrongAgentsFilename(name) {
			return fmt.Errorf("%s: %q lists %q as an allowed file; use %s", rulesPath, directory, name, agentsFilename)
		}
	}
	return nil
}

func checkDirectory(root, directory string, allowed entries, rules repositoryRules) error {
	children, err := os.ReadDir(filepath.Join(root, directory))
	if err != nil {
		return err
	}
	for _, child := range children {
		name := child.Name()
		path := filepath.ToSlash(filepath.Join(directory, name))
		info, err := os.Lstat(filepath.Join(root, path))
		if err != nil {
			return err
		}
		isDir, isFile := info.IsDir(), info.Mode().IsRegular()
		if isFile && wrongAgentsFilename(name) {
			return fmt.Errorf("%q violates %s: use %s", path, rulesPath, agentsFilename)
		}
		if directory == "." {
			switch {
			case name == ".git" && (isDir || isFile):
				continue
			case isDir && slices.Contains(rules.LocalIgnoredDirs, name):
				continue
			case isFile && localOnly(name, rules.LocalIgnoredFiles):
				continue
			}
		}
		switch {
		case isDir && slices.Contains(allowed.Dirs, name):
			if children, managed := rules.Managed[path]; managed {
				if err := checkDirectory(root, path, children, rules); err != nil {
					return err
				}
			}
		case isFile && slices.Contains(allowed.Files, name):
		default:
			return fmt.Errorf("%q (%s) is not allowed by %s: %q allows regular files %v and directories %v; symlinks are forbidden", path, info.Mode().Type(), rulesPath, directory, allowed.Files, allowed.Dirs)
		}
	}
	return nil
}
