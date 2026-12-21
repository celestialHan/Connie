package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"connie/internal/cli/collab"
	"connie/internal/cli/lifecycle"
	"connie/internal/cli/skill"
	"connie/internal/runtime"
	"connie/internal/server"
	"connie/internal/serverapi"
)

var version = "dev"

const sendUsage = "Usage: connie send [--space SPACE] [--target user|router|WORKER_ID] [--reply-to WORK_ID] [--request-id ID] [--json] (--text TEXT | TEXT)"

const help = `Usage: connie <command> [options]

  version, server [run]
  up, stop, status, logs, doctor
  login, skill install, skill show, approvals list
  daemon, collab, attach, detach, context, report, inbox, claim
  space view, workers list, worker spawn, dispatch, steer, cancel, send, reply
  decision request, artifact add, artifacts list

  Usage: connie skill show [--reference router|worker|instance] [--json]
  ` + sendUsage + `
`

func Run(args []string) int {
	args = normalizeJSON(args)
	if len(args) == 0 || slices.Contains([]string{"help", "--help", "-h"}, args[0]) {
		fmt.Print(help)
		return 0
	}
	root, rest := args[0], args[1:]
	if root == "server" {
		args = rest
		if len(args) > 0 && args[0] == "run" {
			args = args[1:]
		}
	}
	if handled, code := lifecycle.RunUtility(args); handled {
		return code
	}
	cmd := invocation{Root: root, JSON: slices.Contains(rest, "--json")}
	switch root {
	case "server":
		return server.Run(args)
	case "version":
		return cmd.versionOutput(rest)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if root == "logs" {
		opts, valid := parseLogs(rest)
		if !valid {
			return cmd.fail("invalid_options", 2)
		}
		return cmd.logOutput(ctx, opts)
	}
	if _, ok := commandRoots[root]; !ok {
		return cmd.fail("unknown_command", 2)
	}
	home, err := runtime.Home()
	if err != nil {
		return cmd.fail("invalid_home", 3)
	}
	cmd.Home = home
	cmd, err = parseCommand(cmd, rest)
	if err != nil {
		return cmd.fail("invalid_options", 2)
	}
	return dispatch(ctx, cmd)
}

func dispatch(ctx context.Context, cmd invocation) int {
	v := cmd.Options
	switch cmd.Name {
	case "up", "daemon start":
		var ready func(status map[string]any)
		if v["foreground"] != "" {
			ready = cmd.emit
		}
		return cmd.finish(lifecycle.Start(ctx, cmd.Home, cmd.Name == "daemon start", v, ready))
	case "daemon run":
		return cmd.finish(nil, lifecycle.RunDaemon(ctx, cmd.Home, v))
	case "stop", "daemon stop":
		return cmd.finish(lifecycle.Stop(ctx, cmd.Home, cmd.Name == "daemon stop", v["component"]))
	case "status", "daemon status", "doctor":
		read, watch, err := lifecycle.PrepareStatus(ctx, cmd.Home, cmd.Name, v)
		if err != nil {
			return cmd.finish(nil, err)
		}
		if watch {
			return cmd.watch(ctx, read)
		}
		return cmd.finish(read())
	case "inbox":
		written := false
		err := collab.ConsumeInbox(ctx, cmd.collabRequest(), serverapi.New, func(out map[string]any) error {
			written = true
			return cmd.writeOutput(out)
		})
		if err != nil && written {
			fmt.Fprintln(os.Stderr, "Inbox output or read confirmation failed. Retry connie inbox.")
			return 3
		}
		if err != nil {
			return cmd.finish(nil, err)
		}
		return 0
	case "skill show":
		content, err := skill.Show(v["reference"])
		return cmd.finish(map[string]any{"skill": "collab", "content": content}, err)
	case "skill install":
		return cmd.finish(skill.Install(cmd.Home, v["force"] != ""))
	default:
		read := func() (map[string]any, error) { return collab.Execute(ctx, cmd.collabRequest(), serverapi.New) }
		if cmd.Name == "context" && v[contextWatch] != "" {
			return cmd.watch(ctx, read)
		}
		return cmd.finish(read())
	}
}
