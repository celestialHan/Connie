package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	agentruntime "connie/internal/daemon/runtime"
	"connie/internal/identity"
	"connie/internal/infra/privatefs"
	"connie/internal/infra/process"
	"connie/skills"
)

type UpOptions struct {
	Port                                  int
	Mock, NoSkill, ForceSkill, DaemonOnly bool
}

func wait(ctx context.Context, timeout time.Duration, ready func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(75 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ready() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func inheritedEnvironment(component string) []string {
	keys := []string{"PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "TMUX"}
	var env []string
	if component == "daemon" {
		keys = append(keys, "SHELL")
		env = agentruntime.Local().GetEnvironmentVariables()
	}
	for _, key := range keys {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func (i *Instance) start(ctx context.Context, which string, user string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	entry := &Component{Generation: identity.ID() + identity.ID()}
	var args []string
	extra := []string{"CONNIE_HOST_MODE=" + i.Mode}
	if which == "server" {
		entry.Key = identity.ID() + identity.ID()
		entry.ConfigHash, err = i.configHash()
		if err != nil {
			return err
		}
		i.Server = entry
		args = []string{"server", "--managed-generation", entry.Generation, "--listen", "127.0.0.1:" + strconv.Itoa(i.Port),
			"--db", filepath.Join(i.Home, "data", "server.db"),
			"--message-attachments", filepath.Join(i.Home, "data", "message-attachments"), "--config", filepath.Join(i.Home, "config", "server.json")}
		extra = append(extra, "CONNIE_MANAGED_INSTANCE="+entry.Key, "CONNIE_MANAGED_LOG="+filepath.Join(i.Home, "logs", "server.log"))
	} else {
		i.Daemon = entry
		args = []string{"daemon", "run", "--server", i.Origin(), "--socket", i.Socket(), "--generation", entry.Generation, "--managed"}
		if i.Mode == "mock" {
			args = append(args, "--mock")
		}
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(extra, "CONNIE_HOME="+i.Home)
	cmd.Env = append(cmd.Env, inheritedEnvironment(which)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	gate, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer gate.Close()
	if err = cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	entry.PID = cmd.Process.Pid
	committed := false
	defer func() {
		if !committed {
			_ = cmd.Process.Kill()
			<-done
			if which == "server" {
				i.Server = nil
			} else {
				i.Daemon = nil
			}
			_ = privatefs.WriteJSON(i.manifest(), i)
		}
	}()
	entry.Identity, err = process.Identity(entry.PID)
	if err != nil {
		return err
	}
	if err = privatefs.WriteJSON(i.manifest(), i); err != nil {
		return err
	}
	if _, err = gate.Write([]byte{1}); err != nil {
		return err
	}
	if err = gate.Close(); err != nil {
		return err
	}
	if err = wait(ctx, 25*time.Second, func() bool {
		select {
		case <-done:
			return true
		default:
		}
		if which == "server" {
			return i.serverRequest(ctx, false) == nil
		}
		status, err := i.DaemonStatus(ctx, user)
		return err == nil && status["ready"] == true
	}); err != nil {
		return fmt.Errorf("%s did not become ready", which)
	}
	select {
	case <-done:
		return fmt.Errorf("%s exited during startup", which)
	default:
	}
	committed = true
	return nil
}

func (i *Instance) Up(ctx context.Context, opts UpOptions) error {
	if err := i.prepare(); err != nil {
		return err
	}
	lock, err := privatefs.Lock(filepath.Join(i.Home, "run", "lifecycle.lock"), false)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = i.load(); err != nil {
		return err
	}
	identity, err := i.identity()
	if err != nil {
		return err
	}
	if !opts.NoSkill {
		if err := skills.Install(i.Home, opts.ForceSkill); err != nil {
			return err
		}
	}
	if i.Port == 0 {
		i.Port = 8787
		i.Mode = "real"
	}
	if opts.Port != 0 && opts.Port != i.Port && (alive(i.Server) || alive(i.Daemon)) {
		return errors.New("managed port differs from requested port")
	}
	if opts.Port != 0 {
		i.Port = opts.Port
	}
	active := alive(i.Server) || alive(i.Daemon)
	requestedMode := "real"
	if opts.Mock {
		requestedMode = "mock"
	}
	if i.Mode != requestedMode && (active || i.Runtime == "go") {
		return errors.New("managed state belongs to a different host mode")
	}
	i.Mode = requestedMode
	i.Version, i.Runtime = 1, "go"
	if err = i.pairWorkbench(identity.Daemon, active); err != nil {
		return err
	}
	startedServer := false
	if i.serverRequest(ctx, false) != nil {
		if alive(i.Server) {
			return errors.New("cannot authenticate the recorded server")
		}
		if opts.DaemonOnly {
			return errors.New("managed server is unavailable")
		}
		if err = i.start(ctx, "server", identity.User); err != nil {
			return err
		}
		startedServer = true
	}
	daemonReady := func() bool {
		status, e := i.DaemonStatus(ctx, identity.User)
		return e == nil && status["ready"] == true
	}
	if daemonReady() {
		return nil
	}
	if startedServer && alive(i.Daemon) {
		// An independently restarted Server needs the surviving Daemon to reconnect.
		if err := wait(ctx, 40*time.Second, func() bool { return !alive(i.Daemon) || daemonReady() }); err != nil {
			return err
		}
		if alive(i.Daemon) {
			return nil
		}
	}
	if alive(i.Daemon) {
		return errors.New("cannot authenticate the recorded daemon")
	}
	err = i.start(ctx, "daemon", identity.User)
	if err != nil && startedServer {
		cleanup, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if i.serverRequest(cleanup, true) == nil && wait(cleanup, 10*time.Second, func() bool { return !alive(i.Server) }) == nil {
			i.Server = nil
			err = errors.Join(err, privatefs.WriteJSON(i.manifest(), i))
		}
	}
	return err
}
