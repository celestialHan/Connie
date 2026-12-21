package cli

import (
	"flag"
	"io"
	"slices"
	"strings"

	"connie/internal/cli/collab"
	"connie/internal/cli/logs"
)

// commandSpec describes syntax. Role selection, required values and mutually
// exclusive options still depend on the individual command and session.
type commandSpec struct {
	role, fields, switches string
	positional             int // -1 allows zero or one
}

const contextWatch = "watch"

var (
	startSpec  = commandSpec{switches: "mock no-open foreground force-skill no-skill-sync", fields: "port"}
	stopSpec   = commandSpec{fields: "component"}
	statusSpec = commandSpec{switches: "watch", fields: "worker"}
)

var commandSpecs = map[string]commandSpec{
	"up":            startSpec,
	"daemon start":  startSpec,
	"daemon run":    {switches: "mock managed", fields: "server socket generation"},
	"stop":          stopSpec,
	"daemon stop":   stopSpec,
	"status":        statusSpec,
	"daemon status": statusSpec,
	"doctor":        statusSpec,
	"skill show":    {fields: "reference"},
	"skill install": {switches: "force"},

	"login":             {role: "user"},
	"approvals list":    {role: "user"},
	"approvals approve": {role: "user", fields: "binding-hash request-id", positional: 1},
	"approvals reject":  {role: "user", fields: "binding-hash request-id", positional: 1},
	"collab start":      {role: "worker", fields: "project-name session request-id mode cwd name tool"},
	"attach":            {role: "worker", fields: "space mode session name cwd request-id tool"},
	"inbox":             {role: "worker", fields: "space session ack after item"},
	"claim":             {role: "worker", fields: "session request-id", positional: 1},
	"detach":            {role: "worker", fields: "session"},
	"context":           {role: "worker", fields: "session", switches: contextWatch},
	"report":            {role: "worker", fields: "session task seq summary evidence request-id state outcome", positional: 1},
	"artifact add":      {role: "worker", fields: "session request-id", positional: 1},
	"space view":        {role: "router", fields: "space"},
	"workers list":      {role: "router", fields: "space"},
	"collab log":        {role: "router", fields: "space after limit"},
	"artifacts list":    {role: "router", fields: "space"},
	"dispatch":          {role: "router", fields: "space worker instruction request-id"},
	"steer":             {role: "router", fields: "space task instruction request-id"},
	"cancel":            {role: "router", fields: "space task reason request-id"},
	"decision request":  {role: "router", fields: "space question request-id"},
	"reply":             {role: "router", fields: "space message text request-id"},
	"send":              {fields: "space target text reply-to request-id", positional: -1},
	"collab finish":     {role: "router", fields: "space summary request-id"},
	"worker spawn":      {role: "router", fields: "space role cwd tool reason request-id"},
}

// A true value means the first word selects a group of subcommands.
var commandRoots = func() map[string]bool {
	roots := make(map[string]bool)
	for name := range commandSpecs {
		root, _, grouped := strings.Cut(name, " ")
		roots[root] = grouped
	}
	return roots
}()

func versionJSON(args []string) bool {
	return len(args) == 1 && args[0] == "--json"
}

type invocation struct {
	Root, Name, Home, Role string
	Options                map[string]string
	Positional             []string
	JSON                   bool
}

func (cmd invocation) collabRequest() collab.Request {
	return collab.Request{Home: cmd.Home, Name: cmd.Name, Role: cmd.Role, Options: cmd.Options, Positional: cmd.Positional}
}

func normalizeJSON(args []string) []string {
	if len(args) > 0 && args[0] == "--json" {
		args = slices.Clone(args[1:])
		if len(args) > 0 {
			args = slices.Insert(args, 1, "--json")
		}
	}
	return args
}

func splitCommand(root string, args []string) (string, []string) {
	if !commandRoots[root] {
		return root, args
	}
	for i, arg := range args {
		if arg == "--json" {
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			return root + " " + arg, slices.Delete(slices.Clone(args), i, i+1)
		}
		break
	}
	if root == "daemon" {
		return "daemon run", args
	}
	return root, args
}

func parseCommand(cmd invocation, args []string) (invocation, error) {
	name, args := splitCommand(cmd.Root, args)
	spec, ok := commandSpecs[name]
	if !ok {
		return cmd, flag.ErrHelp
	}
	watch := name == "context" && slices.Contains(args, "--"+contextWatch)
	if watch {
		args = slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "--"+contextWatch })
	}
	v, pos, err := spec.parse(args)
	if err != nil {
		return cmd, err
	}
	if mode := v["mode"]; mode != "" && mode != "cooperative" {
		return cmd, flag.ErrHelp
	}
	if watch {
		v[contextWatch] = "true"
	}
	if name == "send" && len(pos) != 0 {
		if v["text"] != "" {
			return cmd, flag.ErrHelp
		}
		v["text"] = pos[0]
	}
	cmd.JSON = cmd.JSON || v["json"] != ""
	delete(v, "json")
	cmd.Name, cmd.Role, cmd.Options, cmd.Positional = name, spec.role, v, pos
	return cmd, nil
}

func (spec commandSpec) parse(args []string) (map[string]string, []string, error) {
	v := map[string]string{}
	var rest []string
	boolFields := strings.Fields("json " + spec.switches)
	stringFields := strings.Fields(spec.fields)
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			rest = append(rest, args...)
			break
		}
		if !strings.HasPrefix(arg, "--") {
			rest = append(rest, arg)
			continue
		}
		name, value, inline := strings.Cut(arg[2:], "=")
		if _, ok := v[name]; ok {
			return nil, nil, flag.ErrHelp
		}
		if slices.Contains(boolFields, name) && !inline {
			v[name] = "true"
			continue
		}
		if !slices.Contains(stringFields, name) {
			return nil, nil, flag.ErrHelp
		}
		if !inline {
			if len(args) == 0 || strings.HasPrefix(args[0], "--") {
				return nil, nil, flag.ErrHelp
			}
			value, args = args[0], args[1:]
		}
		if value == "" {
			return nil, nil, flag.ErrHelp
		}
		v[name] = value
	}
	if len(rest) != spec.positional && !(spec.positional == -1 && len(rest) <= 1) {
		return nil, nil, flag.ErrHelp
	}
	return v, rest, nil
}

type logOptions struct {
	logs.Options
	JSON bool
}

func parseLogs(args []string) (logOptions, bool) {
	var opts logOptions
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&opts.Component, "component", "all", "component")
	flags.IntVar(&opts.Tail, "tail", 100, "maximum initial entries")
	flags.BoolVar(&opts.Follow, "follow", false, "follow the logs")
	flags.BoolVar(&opts.JSON, "json", false, "write JSON")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 ||
		opts.Tail < 0 || opts.Tail > 100000 || !slices.Contains([]string{"all", "server", "daemon"}, opts.Component) {
		return opts, false
	}
	seen := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	count := 0
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") && arg != "--" {
			count++
		}
	}
	return opts, count == len(seen)
}
