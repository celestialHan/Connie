package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"connie/server/internal/lifecycle"
)

func logs(args []string) int {
	if slices.ContainsFunc(args, func(arg string) bool {
		return arg == "--daemon-runtime" || arg == "--legacy-root" ||
			strings.HasPrefix(arg, "--daemon-runtime=") || strings.HasPrefix(arg, "--legacy-root=")
	}) {
		forward, _, reason := transitionArgs(args)
		if reason != "" {
			return failure("logs", args, reason, 2)
		}
		args = forward
	}
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	component := flags.String("component", "all", "component")
	tail := flags.Int("tail", 100, "maximum initial entries")
	follow := flags.Bool("follow", false, "follow the logs")
	asJSON := flags.Bool("json", false, "write JSON")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 ||
		*tail < 0 || *tail > 100000 || !slices.Contains([]string{"all", "server", "daemon"}, *component) {
		return failure("logs", args, "invalid_options", 2)
	}
	seen := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	count := 0
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") && arg != "--" {
			count++
		}
	}
	if count != len(seen) {
		return failure("logs", args, "invalid_options", 2)
	}

	home, present := os.LookupEnv("CONNIE_HOME")
	if !present {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return failure("logs", args, "home_unavailable", 3)
		}
		home = filepath.Join(userHome, ".connie")
	}
	if home == "" {
		return failure("logs", args, "home_unavailable", 3)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	encode := json.NewEncoder(os.Stdout).Encode
	entries, err := lifecycle.ReadLogs(ctx, home, *component, *tail, *follow, func(entry lifecycle.LogEntry) error {
		if *asJSON {
			entry["schema_version"] = 1
			entry["command"] = "logs"
			return encode(entry)
		}
		_, err := fmt.Fprintln(os.Stdout, "logs", entry["event"], entry["component"])
		return err
	})
	if err != nil {
		return failure("logs", args, "logs_unavailable", 3)
	}
	if *follow {
		return 0
	}
	if *asJSON {
		_ = encode(map[string]any{"schema_version": 1, "command": "logs", "state": "logs", "entries": entries,
			"checks": []string{}, "warnings": []string{}, "errors": []string{}})
	} else {
		fmt.Println("logs logs")
		for _, entry := range entries {
			_ = encode(entry)
		}
	}
	return 0
}
