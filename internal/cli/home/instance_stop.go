package home

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/pkg/privatefs"
)

func (i *Instance) Stop(ctx context.Context, component string) error {
	return i.stop(ctx, component, nil)
}

func (i *Instance) StopStarted(ctx context.Context, before Instance) error {
	selected := map[string]string{}
	if i.Server != nil && (before.Server == nil || i.Server.Generation != before.Server.Generation) {
		selected["server"] = i.Server.Generation
	}
	if i.Daemon != nil && (before.Daemon == nil || i.Daemon.Generation != before.Daemon.Generation) {
		selected["daemon"] = i.Daemon.Generation
	}
	return i.stop(ctx, "all", selected)
}

func (i *Instance) stop(ctx context.Context, component string, expected map[string]string) error {
	run := filepath.Join(i.Home, "run")
	if err := privatefs.CheckDirectory(run); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	lock, err := privatefs.Lock(filepath.Join(run, "lifecycle.lock"), false)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = i.load(); err != nil {
		return err
	}
	if expected == nil && component != "server" && i.Daemon == nil {
		socket := filepath.Join(i.Home, "run", "control.sock")
		if _, e := os.Lstat(socket); e == nil {
			managedIdentity, err := identity.Read(i.Home)
			if err != nil {
				return err
			}
			if _, err = i.DaemonStatus(ctx, managedIdentity.User); err != nil {
				return err
			}
			var reply struct{ State string }
			if err = ipc.Call(ctx, socket, managedIdentity.User, map[string]string{"op": "shutdown"}, &reply); err != nil {
				return err
			}
			if reply.State != "stopping" {
				return errors.New("daemon shutdown was not confirmed")
			}
			if err = wait(ctx, 5*time.Second, func() bool { _, e := os.Lstat(socket); return os.IsNotExist(e) }); err != nil {
				return err
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}

	if i.Port == 0 {
		return nil
	}
	if i.Daemon != nil && component != "server" && (expected == nil || expected["daemon"] == i.Daemon.Generation) {
		if _, err := os.Lstat(i.Socket()); !os.IsNotExist(err) || alive(i.Daemon) {
			managedIdentity, err := identity.Read(i.Home)
			if err != nil {
				return err
			}
			if _, err = i.DaemonStatus(ctx, managedIdentity.User); err != nil {
				return err
			}
			var ack struct{ Instance string }
			if err = ipc.Call(ctx, i.Socket(), managedIdentity.User, map[string]string{"op": "shutdown"}, &ack); err != nil {
				return err
			}
			if ack.Instance != i.Daemon.Generation {
				return errors.New("shutdown identity mismatch")
			}
			if err := wait(ctx, 5*time.Second, func() bool { _, err := os.Lstat(i.Socket()); return os.IsNotExist(err) && !alive(i.Daemon) }); err != nil {
				return err
			}
		}
		i.Daemon = nil
		if err = privatefs.WriteJSON(i.manifest(), i); err != nil {
			return err
		}
	}
	if i.Server != nil && component != "daemon" && (expected == nil || expected["server"] == i.Server.Generation) {
		if alive(i.Server) || i.serverRequest(ctx, false) == nil {
			if err = i.serverRequest(ctx, true); err != nil {
				return err
			}
			if err = wait(ctx, 10*time.Second, func() bool { return !alive(i.Server) }); err != nil {
				return err
			}
		}
		i.Server = nil
		if err = privatefs.WriteJSON(i.manifest(), i); err != nil {
			return err
		}
	}
	return nil
}
