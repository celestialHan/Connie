package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"connie/server/internal/app"
	"connie/server/internal/host"
)

// The Node transition is available on development builds only.
var version = "dev"

const help = `Usage: connie <command> [options]

  version, server [run]
  up, stop, status, logs, doctor
  login, session open, skill install, approvals
  daemon, collab, attach, detach, context, report, ask-router, inbox, claim
  space view, workers list, worker spawn, dispatch, steer, cancel, reply
  decision request, artifact add, artifacts list

Local commands use the Go runtime by default.
Development builds can pass --daemon-runtime=node --legacy-root /absolute/trusted/package.
`

var localCommands = strings.Fields("up stop status logs doctor login session skill approvals daemon collab attach detach context report ask-router inbox claim space workers worker dispatch steer cancel reply decision artifact artifacts")

func Run(args []string) int {
	if len(args) > 0 && args[0] == "--json" {
		args = slices.Clone(args[1:])
		if len(args) > 0 {
			args = slices.Insert(args, 1, "--json")
		}
	}
	if len(args) == 0 || slices.Contains([]string{"help", "--help", "-h"}, args[0]) {
		fmt.Print(help)
		return 0
	}
	command, rest := args[0], args[1:]
	switch command {
	case "worker-terminal":
		if len(rest) != 1 || host.RunTerminal(rest[0]) != nil {
			return 3
		}
		return 0
	case "server":
		if len(rest) > 0 && rest[0] == "run" {
			rest = rest[1:]
		}
		return app.Run(rest)
	case "--check-pidfd", "--signal-managed", "--check-config", "--hold-lock", "--check-sqlite", "--probe-sqlite-write":
		return app.Run(args)
	case "logs":
		return logs(rest)
	case "version":
		if len(rest) == 0 {
			fmt.Println(version)
			return 0
		}
		if len(rest) == 1 && rest[0] == "--json" {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"schema_version": 1, "version": version})
			return 0
		}
		return failure(command, rest, "invalid_options", 2)
	}
	if !slices.Contains(localCommands, command) {
		return failure(command, rest, "unknown_command", 2)
	}

	if !slices.ContainsFunc(rest, func(arg string) bool {
		return arg == "--daemon-runtime" || strings.HasPrefix(arg, "--daemon-runtime=") || arg == "--legacy-root" || strings.HasPrefix(arg, "--legacy-root=")
	}) {
		return native(command, rest)
	}
	if version != "dev" {
		return failure(command, rest, "transition_disabled", 3)
	}
	forward, root, reason := transitionArgs(rest)
	if reason != "" {
		code := 2
		if reason == "transition_runtime_required" {
			code = 3
		}
		return failure(command, rest, reason, code)
	}
	entry, err := transitionEntry(root)
	if err != nil {
		return failure(command, rest, "invalid_legacy_root", 3)
	}
	binary, err := os.Executable()
	if err != nil {
		return failure(command, rest, "executable_unavailable", 3)
	}
	binary, err = filepath.EvalSymlinks(binary)
	if err != nil {
		return failure(command, rest, "executable_unavailable", 3)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return failure(command, rest, "node_unavailable", 3)
	}
	env := transitionEnvironment(os.Environ(), command, forward)
	argv := append([]string{node, "--disable-warning=ExperimentalWarning", entry, binary, command}, forward...)
	if err := syscall.Exec(node, argv, env); err != nil {
		return failure(command, rest, "node_unavailable", 3)
	}
	return 0
}

func transitionEnvironment(env []string, command string, args []string) []string {
	startsDaemon := command == "up"
	if command == "daemon" {
		first := slices.IndexFunc(args, func(arg string) bool { return arg != "--json" })
		if first >= 0 {
			arg := args[first]
			startsDaemon = arg == "start" || arg != "--" && strings.HasPrefix(arg, "--")
		}
	}
	return slices.DeleteFunc(env, func(item string) bool {
		name, _, _ := strings.Cut(item, "=")
		return name == "NODE_OPTIONS" || name == "NODE_PATH" ||
			(name == "CONNIE_SESSION_PROVIDER" && !startsDaemon)
	})
}

func failure(command string, args []string, reason string, code int) int {
	if slices.Contains(args, "--json") {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"schema_version": 1, "command": command, "state": "error", "checks": []string{},
			"warnings": []string{}, "errors": []string{reason},
		})
	} else {
		_, _ = io.WriteString(os.Stderr, reason+"\n")
	}
	return code
}

func transitionArgs(args []string) (forward []string, root, reason string) {
	var runtime string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			forward = append(append(forward, arg), args...)
			break
		}
		name, value, inline := strings.Cut(arg, "=")
		var dst *string
		switch name {
		case "--daemon-runtime":
			dst = &runtime
		case "--legacy-root":
			dst = &root
		default:
			forward = append(forward, arg)
			continue
		}
		if !inline {
			if len(args) == 0 || strings.HasPrefix(args[0], "--") {
				return nil, "", "invalid_options"
			}
			value, args = args[0], args[1:]
		}
		if *dst != "" || value == "" {
			return nil, "", "invalid_options"
		}
		*dst = value
	}
	if runtime != "node" || root == "" {
		return nil, "", "transition_runtime_required"
	}
	return forward, root, ""
}

func transitionEntry(root string) (string, error) {
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("legacy root must be absolute")
	}
	root = filepath.Clean(root)
	entry := filepath.Join(root, "local", "stage-a-transition.mjs")
	real, err := filepath.EvalSymlinks(entry)
	if err != nil {
		return "", err
	}
	if real != entry {
		return "", fmt.Errorf("legacy entry contains a symbolic link")
	}
	for _, path := range []string{root, filepath.Dir(entry), entry} {
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Getuid()) && stat.Uid != 0 ||
			info.Mode().Perm()&0022 != 0 || (path != entry && !info.IsDir()) ||
			(path == entry && (!info.Mode().IsRegular() || stat.Nlink != 1)) {
			return "", fmt.Errorf("unsafe legacy package path")
		}
	}
	return entry, nil
}
