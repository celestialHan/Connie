package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"connie/internal/cli/lifecycle"
	"connie/internal/cli/logs"
	"connie/internal/infra/privatefs"
	"connie/internal/infra/slogx"
	"connie/internal/ipc"
	"connie/internal/serverapi"
)

func (cmd invocation) fail(reason string, code int) int {
	if cmd.JSON {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"schema_version": 1, "command": cmd.Root, "state": "error", "checks": []string{},
			"warnings": []string{}, "errors": []string{reason},
		})
	} else {
		_, _ = io.WriteString(os.Stderr, reason+"\n")
		if cmd.Root == "send" && reason == "invalid_options" {
			_, _ = fmt.Fprintln(os.Stderr, sendUsage)
			_, _ = fmt.Fprintln(os.Stderr, "Use a bound Worker session or role credentials. Workers send to router. Routers must specify a Worker ID. If both roles are available, specify --target.")
		}
	}
	return code
}

func failureDetails(err error) (string, int) {
	switch {
	case errors.Is(err, flag.ErrHelp), errors.Is(err, serverapi.ErrInvalidInput):
		return "invalid_options", 2
	case errors.Is(err, lifecycle.ErrInvalidSocket):
		return "invalid_socket", 2
	case errors.Is(err, lifecycle.ErrInvalidServer):
		return "invalid_server", 2
	case errors.Is(err, lifecycle.ErrShutdown):
		return "shutdown_failed", 3
	case errors.Is(err, lifecycle.ErrStartupCancelled):
		return "startup_cancelled", 3
	case errors.Is(err, lifecycle.ErrServerUnavailable):
		return "server_unavailable", 3
	case errors.Is(err, lifecycle.ErrDaemon):
		return "daemon_failed", 3
	case errors.Is(err, lifecycle.ErrInvalidInstance):
		return "invalid_instance", 3
	case errors.Is(err, privatefs.ErrLocked):
		return "locked", 4
	}
	var fault *serverapi.HTTPError
	var ipcFault *ipc.ResponseError
	var code string
	switch {
	case errors.As(err, &fault):
		code = fault.Code
	case errors.As(err, &ipcFault):
		code = ipcFault.Code
	}
	// Only known public codes can be written to the terminal.
	switch code {
	case "unauthorized", "not_ready", "invalid_request", "invalid_binding",
		"conflict", "request_conflict", "expired", "not_found", "claim_outcome_unknown":
		return code, 3
	}
	return "unavailable", 3
}

func (cmd invocation) finish(out map[string]any, err error) int {
	if err != nil {
		return cmd.fail(failureDetails(err))
	}
	if cmd.Name == "daemon run" || cmd.Options["foreground"] != "" {
		return 0
	}
	if cmd.Name == "skill show" && !cmd.JSON {
		fmt.Print(out["content"])
		return 0
	}
	cmd.emit(out)
	if cmd.Name == "status" && out["state"] == "stopped" {
		return 6
	}
	return 0
}

func (cmd invocation) watch(ctx context.Context, read func() (map[string]any, error)) int {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		out, err := read()
		if err != nil {
			return cmd.finish(nil, err)
		}
		cmd.emit(out)
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
		}
	}
}

func (cmd invocation) emit(out map[string]any) {
	if err := cmd.writeOutput(out); err != nil && !errors.Is(err, syscall.EPIPE) {
		fmt.Fprintln(os.Stderr, "output failed")
	}
}

func (cmd invocation) writeOutput(out map[string]any) error {
	if out == nil {
		out = map[string]any{}
	}
	out["schema_version"], out["command"] = 1, cmd.Root
	for _, key := range []string{"checks", "warnings", "errors"} {
		if out[key] == nil {
			out[key] = []any{}
		}
	}
	enc := json.NewEncoder(os.Stdout)
	if !cmd.JSON {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(out)
}

func (cmd invocation) logOutput(ctx context.Context, opts logOptions) int {
	encode := json.NewEncoder(os.Stdout).Encode
	entries, err := logs.Read(ctx, opts.Options, func(entry slogx.LogEntry) error {
		if opts.JSON {
			entry["schema_version"] = 1
			entry["command"] = "logs"
		}
		return encode(entry)
	})
	if errors.Is(err, logs.ErrHomeUnavailable) {
		return cmd.fail("home_unavailable", 3)
	}
	if err != nil {
		return cmd.fail("logs_unavailable", 3)
	}
	if opts.Follow {
		return 0
	}
	if opts.JSON {
		cmd.JSON = true
		cmd.emit(map[string]any{"state": "logs", "entries": entries})
	} else {
		fmt.Println("logs logs")
		for _, entry := range entries {
			_ = encode(entry)
		}
	}
	return 0
}

func (cmd invocation) versionOutput(args []string) int {
	if len(args) == 0 {
		fmt.Println(version)
		return 0
	}
	if versionJSON(args) {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"schema_version": 1, "version": version})
		return 0
	}
	return cmd.fail("invalid_options", 2)
}
