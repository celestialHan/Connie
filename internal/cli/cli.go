package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"connie/internal/local/host"
	"connie/internal/server"
)

var version = "dev"

const help = `Usage: connie <command> [options]

  version, server [run]
  up, stop, status, logs, doctor
  login, session open, skill install, skill show, approvals setup, approvals list
  daemon, collab, attach, detach, context, report, inbox, claim
  space view, workers list, worker spawn, dispatch, steer, cancel, send, reply
  decision request, artifact add, artifacts list

  Usage: connie skill show [--reference router|worker|instance] [--json]
  ` + sendUsage + `
`

const sendUsage = "Usage: connie send [--space SPACE] [--target router|WORKER_ID] [--reply-to WORK_ID] [--request-id ID] [--json] (--text TEXT | TEXT)"

var localCommands = strings.Fields("up stop status logs doctor login session skill approvals daemon collab attach detach context report inbox claim space workers worker dispatch steer cancel send reply decision artifact artifacts")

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
		return server.Run(rest, server.Workbench{Sessions: workbenchSessions, Approvals: workbenchRouterApproval, Login: workbenchLogin})
	case "--check-pidfd", "--signal-managed", "--check-config", "--hold-lock", "--check-sqlite", "--probe-sqlite-write":
		return server.Run(args, server.Workbench{})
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

	return native(command, rest)
}

func failure(command string, args []string, reason string, code int) int {
	if slices.Contains(args, "--json") {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"schema_version": 1, "command": command, "state": "error", "checks": []string{},
			"warnings": []string{}, "errors": []string{reason},
		})
	} else {
		_, _ = io.WriteString(os.Stderr, reason+"\n")
		if command == "send" && reason == "invalid_options" {
			_, _ = fmt.Fprintln(os.Stderr, sendUsage)
			_, _ = fmt.Fprintln(os.Stderr, "Use a bound Worker session or role credentials. Workers send to router. Routers must specify a Worker ID. If both roles are available, specify --target.")
		}
	}
	return code
}
