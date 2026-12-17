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

	"connie/internal/pkg/slogx"
)

type logOptions struct {
	component      string
	tail           int
	follow, asJSON bool
}

func (opts *logOptions) flags() *flag.FlagSet {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.component, "component", "all", "component")
	flags.IntVar(&opts.tail, "tail", 100, "maximum initial entries")
	flags.BoolVar(&opts.follow, "follow", false, "follow the logs")
	flags.BoolVar(&opts.asJSON, "json", false, "write JSON")
	return flags
}

func (opts *logOptions) parse(args []string) bool {
	flags := opts.flags()
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 ||
		opts.tail < 0 || opts.tail > 100000 || !slices.Contains([]string{"all", "server", "daemon"}, opts.component) {
		return false
	}
	seen := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	count := 0
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") && arg != "--" {
			count++
		}
	}
	return count == len(seen)
}

func logs(args []string) int {
	var opts logOptions
	if !opts.parse(args) {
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
	entries, err := slogx.ReadLogs(ctx, home, opts.component, opts.tail, opts.follow, func(entry slogx.LogEntry) error {
		if opts.asJSON {
			entry["schema_version"] = 1
			entry["command"] = "logs"
			return encode(entry)
		}
		return encode(entry)
	})
	if err != nil {
		return failure("logs", args, "logs_unavailable", 3)
	}
	if opts.follow {
		return 0
	}
	if opts.asJSON {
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
