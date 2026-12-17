package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	homectl "connie/internal/cli/home"
	"connie/internal/local/collabclient"
	"connie/internal/local/daemon"
	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/pkg/privatefs"
	"connie/skills"
)

type values map[string]string

func options(args []string, bools, stringsAllowed string, positional int) (values, []string, error) {
	v := values{}
	var rest []string
	boolFields := strings.Fields("json " + bools)
	stringFields := strings.Fields(stringsAllowed)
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
	if len(rest) != positional && !(positional == -1 && len(rest) <= 1) {
		return nil, nil, flag.ErrHelp
	}
	return v, rest, nil
}

func native(command string, args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	home, err := homectl.Home()
	if err != nil {
		return failure(command, args, "invalid_home", 3)
	}
	name := command
	bare := slices.DeleteFunc(slices.Clone(args), func(v string) bool { return v == "--json" })
	if slices.Contains([]string{"daemon", "session", "skill", "approvals", "collab", "space", "workers", "worker", "decision", "artifact", "artifacts"}, command) {
		if len(bare) > 0 && !strings.HasPrefix(bare[0], "-") {
			name += " " + bare[0]
			at := slices.Index(args, bare[0])
			args = slices.Delete(slices.Clone(args), at, at+1)
		} else if command == "daemon" {
			name = "daemon run"
		}
	}
	var out map[string]any
	code := 0
	switch name {
	case "approvals setup":
		if len(args) != 0 {
			return failure(command, args, "invalid_options", 2)
		}
		if err := identity.Enroll(ctx, home, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 3
		}
		out = map[string]any{"state": "enrolled"}
	case "up", "daemon start":
		v, _, e := options(args, "mock no-open foreground force-skill no-skill-sync", "port router-backend", 0)
		if e != nil || v["mock"] != "" && v["router-backend"] != "" || v["force-skill"] != "" && v["no-skill-sync"] != "" {
			return failure(command, args, "invalid_options", 2)
		}
		opts := homectl.UpOptions{Mock: v["mock"] != "", Backend: v["router-backend"], NoSkill: v["no-skill-sync"] != "", ForceSkill: v["force-skill"] != "", DaemonOnly: name == "daemon start"}
		if opts.Backend != "" && opts.Backend != "app-server" && opts.Backend != "exec" {
			return failure(command, args, "invalid_options", 2)
		}
		if v["port"] != "" {
			opts.Port, e = strconv.Atoi(v["port"])
			if e != nil || opts.Port < 1 || opts.Port > 65535 {
				return failure(command, args, "invalid_options", 2)
			}
		}
		i := homectl.Instance{Home: home}
		before, _ := homectl.Load(home)
		err = i.Up(ctx, opts)
		if err == nil {
			out, err = i.Status(ctx)
		}
		if err == nil && v["foreground"] != "" {
			emitNative(command, out, v)
			<-ctx.Done()
			deadline, done := context.WithTimeout(context.Background(), 20*time.Second)
			defer done()
			if i.StopStarted(deadline, before) != nil {
				return failure(command, args, "shutdown_failed", 3)
			}
			return 0
		}
	case "daemon run":
		v, _, e := options(args, "mock managed", "server socket generation router-backend", 0)
		if e != nil {
			return failure(command, args, "invalid_options", 2)
		}
		backend := v["router-backend"]
		if backend == "" {
			backend = "app-server"
		}
		if backend != "app-server" && backend != "exec" {
			return failure(command, args, "invalid_options", 2)
		}
		if v["managed"] != "" {
			var gate [1]byte
			if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil || gate[0] != 1 {
				return failure(command, args, "startup_cancelled", 3)
			}
		}
		socket := v["socket"]
		if socket == "" {
			socket = filepath.Join(home, "run", "control.sock")
		}
		if filepath.Dir(socket) != filepath.Join(home, "run") {
			return failure(command, args, "invalid_socket", 2)
		}
		origin := v["server"]
		if origin == "" {
			i, err := homectl.Load(home)
			if err != nil || i.Port == 0 {
				return failure(command, args, "server_unavailable", 3)
			}
			origin = i.Origin()
		}
		if v["managed"] != "" && !homectl.IsLoopbackOrigin(origin) {
			return failure(command, args, "invalid_server", 2)
		}
		syscall.Umask(0077)
		if err := daemon.Run(ctx, home, origin, socket, v["generation"], backend, v["mock"] != ""); err != nil {
			return failure(command, args, "daemon_failed", 3)
		}
		return 0
	case "stop", "daemon stop":
		v, _, e := options(args, "", "component", 0)
		if e != nil {
			return failure(command, args, "invalid_options", 2)
		}
		component := v["component"]
		if name == "daemon stop" {
			component = "daemon"
		}
		if component != "" && !slices.Contains([]string{"server", "daemon", "all"}, component) {
			return failure(command, args, "invalid_options", 2)
		}
		i := homectl.Instance{Home: home}
		err = i.Stop(ctx, component)
		out = map[string]any{"state": "stopped", "runtime": "go"}
	case "status", "daemon status", "doctor":
		v, _, e := options(args, "watch intervene", "worker", 0)
		if e != nil || v["intervene"] != "" && (v["watch"] != "" || v["worker"] == "") {
			return failure(command, args, "invalid_options", 2)
		}
		i, e := homectl.Load(home)
		if e != nil {
			return failure(command, args, "invalid_instance", 3)
		}
		if name == "doctor" {
			err = i.Doctor()
			if err == nil && i.Port == 0 {
				out = map[string]any{"state": "ready", "runtime": "go"}
				break
			}
		}
		read := func() (map[string]any, error) {
			if v["worker"] == "" && name != "daemon status" {
				return i.Status(ctx)
			}
			identity, e := identity.Read(home)
			if e != nil {
				return nil, e
			}
			if v["worker"] == "" {
				return i.DaemonStatus(ctx, identity.User)
			}
			op := "worker_status"
			if v["intervene"] != "" {
				op = "intervene"
			}
			var result map[string]any
			e = ipc.Call(ctx, i.Socket(), identity.User, map[string]string{"op": op, "worker_id": v["worker"]}, &result)
			return result, e
		}
		if err == nil {
			out, err = read()
		}
		if err == nil && v["watch"] != "" {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for err == nil {
				emitNative(command, out, v)
				select {
				case <-ctx.Done():
					return 0
				case <-ticker.C:
				}
				out, err = read()
			}
		}
		if out["state"] == "stopped" && name == "status" {
			code = 6
		}
	case "context":
		if !slices.Contains(args, "--watch") {
			out, err = collaboration(ctx, home, name, args, collabclient.New)
			break
		}
		watchArgs := slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "--watch" })
		v := values{}
		if slices.Contains(args, "--json") {
			v["json"] = "true"
		}
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			out, err = collaboration(ctx, home, name, watchArgs, collabclient.New)
			if err != nil {
				break
			}
			emitNative(command, out, v)
			select {
			case <-ctx.Done():
				return 0
			case <-tick.C:
			}
		}

	case "skill show":
		v, _, e := options(args, "", "reference", 0)
		if e != nil {
			return failure(command, args, "invalid_options", 2)
		}
		content, ok := skills.Guide(v["reference"])
		if !ok {
			return failure(command, args, "invalid_options", 2)
		}
		if v["json"] == "" {
			fmt.Print(string(content))
			return 0
		}
		out = map[string]any{"skill": "collab", "content": string(content)}
	case "skill install":
		v, _, e := options(args, "force", "", 0)
		if e != nil {
			return failure(command, args, "invalid_options", 2)
		}
		err = homectl.InstallSkill(home, v["force"] != "")
		out = map[string]any{"state": "installed", "skill": "collab"}
	default:
		out, err = collaboration(ctx, home, name, args, collabclient.New)
	}
	if err != nil {
		reason := "unavailable"
		if errors.Is(err, flag.ErrHelp) {
			reason = "invalid_options"
			code = 2
		} else if errors.Is(err, privatefs.ErrLocked) {
			reason = "locked"
			code = 4
		} else {
			code = 3
		}
		var fault *collabclient.HTTPError
		var ipcFault *ipc.ResponseError
		var faultCode string
		switch {
		case errors.As(err, &fault):
			faultCode = fault.Code
		case errors.As(err, &ipcFault):
			faultCode = ipcFault.Code
		}
		if slices.Contains([]string{"unauthorized", "not_ready", "invalid_request", "invalid_binding",
			"conflict", "request_conflict", "expired", "not_found", "claim_outcome_unknown"}, faultCode) {
			reason = faultCode
		}
		return failure(command, args, reason, code)
	}
	v := values{}
	if slices.Contains(args, "--json") {
		v["json"] = "true"
	}
	emitNative(command, out, v)
	return code
}

func emitNative(command string, out map[string]any, v values) {
	if out == nil {
		out = map[string]any{}
	}
	out["schema_version"], out["command"] = 1, command
	for _, key := range []string{"checks", "warnings", "errors"} {
		if out[key] == nil {
			out[key] = []any{}
		}
	}
	enc := json.NewEncoder(os.Stdout)
	if v["json"] == "" {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(out); err != nil && !errors.Is(err, syscall.EPIPE) {
		fmt.Fprintln(os.Stderr, "output failed")
	}
}
