package lifecycle

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"connie/internal/daemon"
	"connie/internal/identity"
	"connie/internal/ipc"
	"connie/internal/runtime"
)

var (
	ErrShutdown          = errors.New("shutdown failed")
	ErrStartupCancelled  = errors.New("startup cancelled")
	ErrInvalidSocket     = errors.New("invalid socket")
	ErrServerUnavailable = errors.New("server unavailable")
	ErrInvalidServer     = errors.New("invalid server")
	ErrDaemon            = errors.New("daemon failed")
	ErrInvalidInstance   = errors.New("invalid instance")
)

// With a foreground callback, Start publishes the initial status before waiting for shutdown.
func Start(ctx context.Context, home string, daemonOnly bool, v map[string]string, foreground func(status map[string]any)) (map[string]any, error) {
	if v["force-skill"] != "" && v["no-skill-sync"] != "" {
		return nil, flag.ErrHelp
	}
	opts := runtime.UpOptions{Mock: v["mock"] != "", NoSkill: v["no-skill-sync"] != "", ForceSkill: v["force-skill"] != "", DaemonOnly: daemonOnly}
	if v["port"] != "" {
		port, err := strconv.Atoi(v["port"])
		if err != nil || port < 1 || port > 65535 {
			return nil, flag.ErrHelp
		}
		opts.Port = port
	}
	i := runtime.Instance{Home: home}
	before, _ := runtime.Load(home)

	if err := i.Up(ctx, opts); err != nil {
		return nil, err
	}
	out, err := i.Status(ctx)
	if err == nil && foreground != nil {
		foreground(out)
		<-ctx.Done()
		deadline, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		if i.StopStarted(deadline, before) != nil {
			return nil, ErrShutdown
		}
		return nil, nil
	}

	return out, err
}

func RunDaemon(ctx context.Context, home string, v map[string]string) error {
	if v["managed"] != "" {
		var gate [1]byte
		if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil || gate[0] != 1 {
			return ErrStartupCancelled
		}
	}
	socket := v["socket"]
	if socket == "" {
		socket = filepath.Join(home, "run", "control.sock")
	}
	if filepath.Dir(socket) != filepath.Join(home, "run") {
		return ErrInvalidSocket
	}
	origin := v["server"]
	if origin == "" {
		i, err := runtime.Load(home)
		if err != nil || i.Port == 0 {
			return ErrServerUnavailable
		}
		origin = i.Origin()
	}
	if v["managed"] != "" && !runtime.IsLoopbackOrigin(origin) {
		return ErrInvalidServer
	}
	syscall.Umask(0077)
	if err := daemon.Run(ctx, home, origin, socket, v["generation"], v["mock"] != ""); err != nil {
		return ErrDaemon
	}
	return nil
}

func Stop(ctx context.Context, home string, daemonOnly bool, component string) (map[string]any, error) {
	if daemonOnly {
		component = "daemon"
	}
	if component != "" && !slices.Contains([]string{"server", "daemon", "all"}, component) {
		return nil, flag.ErrHelp
	}
	i := runtime.Instance{Home: home}

	err := i.Stop(ctx, component)
	return map[string]any{"state": "stopped", "runtime": "go"}, err
}

// PrepareStatus verifies the instance once and keeps all reads bound to that instance.
func PrepareStatus(ctx context.Context, home, name string, v map[string]string) (read func() (map[string]any, error), watch bool, err error) {
	i, e := runtime.Load(home)
	if e != nil {
		return nil, false, ErrInvalidInstance
	}
	if name == "doctor" {
		if err := i.Doctor(); err != nil {
			return nil, false, err
		}
		if i.Port == 0 {
			return func() (map[string]any, error) { return map[string]any{"state": "ready", "runtime": "go"}, nil }, false, nil
		}
	}
	read = func() (map[string]any, error) {
		if v["worker"] == "" && name != "daemon status" {
			return i.Status(ctx)
		}
		id, e := identity.Read(home)
		if e != nil {
			return nil, e
		}
		if v["worker"] == "" {
			return i.DaemonStatus(ctx, id.User)
		}
		var result map[string]any
		e = ipc.Call(ctx, i.Socket(), id.User, map[string]string{"op": "worker_status", "worker_id": v["worker"]}, &result)
		return result, e
	}

	return read, v["watch"] != "", nil
}
