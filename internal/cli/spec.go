package cli

import "strings"

// commandSpec describes syntax. Role selection, required values and mutually
// exclusive options still depend on the individual command and session.
type commandSpec struct {
	role, fields, switches string
	positional             int  // -1 allows zero or one
	noArgs                 bool // Reject even --json and the -- terminator.
}

const contextWatch = "watch"

var (
	startSpec  = commandSpec{switches: "mock no-open foreground force-skill no-skill-sync", fields: "port router-backend"}
	stopSpec   = commandSpec{fields: "component"}
	statusSpec = commandSpec{switches: "watch intervene", fields: "worker"}
)

var nativeCommands = map[string]commandSpec{
	"up":            startSpec,
	"daemon start":  startSpec,
	"daemon run":    {switches: "mock managed", fields: "server socket generation router-backend"},
	"stop":          stopSpec,
	"daemon stop":   stopSpec,
	"status":        statusSpec,
	"daemon status": statusSpec,
	"doctor":        statusSpec,
	"skill show":    {fields: "reference"},
	"skill install": {switches: "force"},

	"login":             {role: "user"},
	"session open":      {role: "user", fields: "cwd tool"},
	"approvals setup":   {noArgs: true},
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
var nativeRoots = func() map[string]bool {
	roots := make(map[string]bool)
	for name := range nativeCommands {
		root, _, grouped := strings.Cut(name, " ")
		roots[root] = grouped
	}
	return roots
}()

func validReportKind(kind string) bool {
	return kind == "progress" || kind == "blocked" || kind == "result"
}

func versionJSON(args []string) bool {
	return len(args) == 1 && args[0] == "--json"
}
