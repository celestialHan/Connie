package home

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/pkg/privatefs"
	"connie/internal/pkg/process"
	"connie/internal/pkg/sqlitecheck"
	"connie/skills"
)

type Component struct {
	Identity   string `json:"process_identity"`
	ConfigHash string `json:"config_hash,omitempty"`
	PID        int    `json:"pid"`
	Generation string `json:"generation"`
	Key        string `json:"key,omitempty"`
}

type Instance struct {
	Version int        `json:"schema_version"`
	Runtime string     `json:"runtime"`
	Port    int        `json:"port"`
	Mode    string     `json:"host_mode"`
	Backend string     `json:"backend"`
	Server  *Component `json:"server,omitempty"`
	Daemon  *Component `json:"daemon,omitempty"`
	Home    string     `json:"-"`
}

type UpOptions struct {
	Port                                  int
	Mock, NoSkill, ForceSkill, DaemonOnly bool
	Backend                               string
}

func Home() (string, error) {
	value := os.Getenv("CONNIE_HOME")
	if value == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		value = filepath.Join(home, ".connie")
	}
	return filepath.Abs(value)
}

func createDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	return privatefs.CheckDirectory(path)
}

func (i *Instance) prepare() error {
	if err := createDir(i.Home); err != nil {
		return err
	}
	for _, subdir := range []string{"run", "config", "data", "logs", "router-home", "router-work", "worker-home", "data/artifacts", "data/message-attachments", "data/workspace"} {
		if err := createDir(filepath.Join(i.Home, subdir)); err != nil {
			return err
		}
	}
	return nil
}

func (i *Instance) manifest() string { return filepath.Join(i.Home, "run", "instance.json") }
func (i *Instance) Origin() string   { return "http://127.0.0.1:" + strconv.Itoa(i.Port) }
func (i *Instance) Socket() string {
	if i.Daemon == nil {
		return ""
	}
	return filepath.Join(i.Home, "run", "d-"+i.Daemon.Generation[:12]+".sock")
}

var generationPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (i *Instance) load() error {
	saved := Instance{Home: i.Home}
	err := privatefs.ReadJSON(i.manifest(), &saved)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if saved.Runtime != "go" || saved.Version != 1 || saved.Port < 1 || saved.Port > 65535 ||
		(saved.Mode != "real" && saved.Mode != "mock") || (saved.Backend != "app-server" && saved.Backend != "exec") {
		return errors.New("incompatible managed instance")
	}
	for _, component := range []*Component{saved.Server, saved.Daemon} {
		if component != nil && (component.PID < 2 || !generationPattern.MatchString(component.Generation)) {
			return errors.New("invalid component identity")
		}
	}
	if saved.Server != nil && (!generationPattern.MatchString(saved.Server.Key) || !generationPattern.MatchString(saved.Server.ConfigHash)) {
		return errors.New("invalid server identity")
	}
	*i = saved
	return nil
}

func Load(home string) (Instance, error) {
	i := Instance{Home: home}
	err := i.load()
	return i, err
}

func digest(v string) string { sum := sha256.Sum256([]byte(v)); return hex.EncodeToString(sum[:]) }

func (i *Instance) identity() (identity.Identity, error) {
	managedIdentity, err := identity.Read(i.Home)
	config := filepath.Join(i.Home, "config", "server.json")
	if errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(config); !os.IsNotExist(err) {
			return managedIdentity, errors.New("existing server configuration has no managed identity")
		}
		managedIdentity, err = identity.Create(i.Home)
		if err != nil {
			return managedIdentity, err
		}
	} else if err != nil {
		return managedIdentity, err
	}
	if _, err := os.Lstat(config); os.IsNotExist(err) {
		err = privatefs.WriteJSON(config, map[string]any{
			"mock": false, "fixture_bearer": "disabled", "executors": []any{}, "mock_sources": []any{}, "artifact_media_types": []string{"text/plain"},
			"collab_credentials": []any{
				map[string]any{"bearer_hash": digest(managedIdentity.User), "bearer_segments": 1, "role": "user", "subject": "local-user"},
				map[string]any{"bearer_hash": digest(managedIdentity.Control), "bearer_segments": 1, "role": "daemon", "subject": "local-controller", "owner_id": "local-user",
					"daemon_id": managedIdentity.Daemon, "scope": map[string]any{"directories": []string{filepath.Join(i.Home, "data", "workspace")}, "actions": []string{"edit"}}},
			},
		})
		if err != nil {
			return managedIdentity, err
		}
	}
	f, err := privatefs.Open(config, os.O_RDONLY, false)
	if err != nil {
		return managedIdentity, err
	}
	f.Close()
	return managedIdentity, nil
}

func InstallSkill(home string, force bool) error {
	if err := installSkillAt(home, force); err != nil {
		return err
	}
	return installSkillAt(filepath.Join(home, "router-home"), force)
}

func installSkillAt(home string, force bool) error {
	if err := createDir(home); err != nil {
		return err
	}
	for _, dir := range []string{"skills", "skills/collab"} {
		if err := createDir(filepath.Join(home, dir)); err != nil {
			return err
		}
	}
	path := filepath.Join(home, "skills", "collab", "SKILL.md")
	existing, err := privatefs.Open(path, os.O_RDONLY, false)
	if err == nil {
		raw, readErr := io.ReadAll(io.LimitReader(existing, int64(len(skills.Collab))+1))
		existing.Close()
		if readErr != nil {
			return readErr
		}
		if bytes.Equal(raw, skills.Collab) {
			return nil
		}
		if !force {
			return errors.New("user-modified collaboration skill")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return privatefs.Write(path, skills.Collab)
}

func (i *Instance) serverRequest(ctx context.Context, stop bool) error {
	if i.Server == nil {
		return errors.New("server is stopped")
	}
	if !stop {
		hash, err := i.configHash()
		if err != nil || hash != i.Server.ConfigHash {
			return errors.New("managed server configuration changed")
		}
	}
	path, method, prefix := "/healthz", http.MethodGet, ""
	if stop {
		path, method, prefix = "/_connie/shutdown", http.MethodPost, "stopping:"
	}
	challenge := identity.ID() + identity.ID()
	mac := func(value string) []byte {
		h := hmac.New(sha256.New, []byte(i.Server.Key))
		h.Write([]byte(value))
		return h.Sum(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, i.Origin()+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Connie-Challenge", challenge)
	if stop {
		req.Header.Set("X-Connie-Shutdown", hex.EncodeToString(mac("stop:"+challenge)))
	}
	transport := &http.Transport{DisableKeepAlives: true}
	client := http.Client{Timeout: time.Second, Transport: transport, CheckRedirect: func(request *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	proof, _ := hex.DecodeString(res.Header.Get("X-Connie-Instance"))
	if !hmac.Equal(proof, mac(prefix+challenge)) || !stop && res.StatusCode != 200 || stop && res.StatusCode != 202 {
		return errors.New("managed server identity challenge failed")
	}
	return nil
}

func (i *Instance) DaemonStatus(ctx context.Context, user string) (map[string]any, error) {
	socket := i.Socket()
	if socket == "" {
		socket = filepath.Join(i.Home, "run", "control.sock")
	}
	var status map[string]any
	err := ipc.Call(ctx, socket, user, map[string]string{"op": "status"}, &status)
	if i.Daemon != nil && err == nil && (status["instance"] != i.Daemon.Generation || status["pid"] != float64(i.Daemon.PID)) {
		return nil, errors.New("daemon identity mismatch")
	}
	return status, err
}

func (i *Instance) Status(ctx context.Context) (map[string]any, error) {
	result := map[string]any{"state": "stopped", "runtime": "go"}
	if i.Port == 0 {
		return result, nil
	}
	result["port"], result["url"], result["host_mode"] = i.Port, i.Origin()+"/workbench/", i.Mode
	if i.Server != nil {
		result["server_pid"] = i.Server.PID
	}
	if i.Daemon != nil {
		result["daemon_pid"] = i.Daemon.PID
	}
	if i.Server != nil || i.Daemon != nil {
		result["state"] = "unhealthy"
	}
	if i.serverRequest(ctx, false) != nil {
		return result, nil //nolint:nilerr // Server probe failure is represented by the status state.
	}
	managedIdentity, err := identity.Read(i.Home)
	if err != nil {
		return nil, err
	}
	status, err := i.DaemonStatus(ctx, managedIdentity.User)
	if err != nil || status["ready"] != true {
		return result, nil //nolint:nilerr // Daemon probe failure leaves the instance unhealthy.
	}
	result["host"], result["state"] = status["host"], "running"
	if c, ok := status["host"].(map[string]any); ok && c["state"] == "degraded" {
		result["state"] = "degraded"
	}
	return result, nil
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
			"--db", filepath.Join(i.Home, "data", "server.db"), "--artifacts", filepath.Join(i.Home, "data", "artifacts"),
			"--message-attachments", filepath.Join(i.Home, "data", "message-attachments"), "--config", filepath.Join(i.Home, "config", "server.json")}
		extra = append(extra, "CONNIE_MANAGED_INSTANCE="+entry.Key, "CONNIE_MANAGED_LOG="+filepath.Join(i.Home, "logs", "server.log"))
	} else {
		i.Daemon = entry
		args = []string{"daemon", "run", "--server", i.Origin(), "--socket", i.Socket(), "--generation", entry.Generation, "--router-backend", i.Backend, "--managed"}
		if i.Mode == "mock" {
			args = append(args, "--mock")
		}
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(extra, "CONNIE_HOME="+i.Home)
	for _, key := range []string{"PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "CONNIE_CODEX_BIN", "DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "TMUX"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	if which == "daemon" {
		for _, key := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "TRAECLI_HOME"} {
			if v, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+v)
			}
		}
	}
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

func alive(c *Component) bool {
	if c == nil {
		return false
	}
	identity, err := process.Identity(c.PID)
	if err == nil && c.Identity != "" {
		return c.Identity == identity
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	err = syscall.Kill(c.PID, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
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
		if err := InstallSkill(i.Home, opts.ForceSkill); err != nil {
			return err
		}
	}
	if i.Port == 0 {
		i.Port = 8787
		i.Mode, i.Backend = "real", "app-server"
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
	if opts.Backend != "" && opts.Backend != i.Backend && active {
		return errors.New("managed backend differs from requested backend")
	}
	if opts.Backend != "" {
		i.Backend = opts.Backend
	} else if !active {
		i.Backend = "app-server"
	}
	i.Version, i.Runtime = 1, "go"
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
	if status, e := i.DaemonStatus(ctx, identity.User); e == nil && status["ready"] == true {
		return nil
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

func (i *Instance) Doctor() error {
	if err := privatefs.CheckDirectory(i.Home); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	dir := filepath.Join(i.Home, "data")
	if err := privatefs.CheckDirectory(dir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, name := range []string{"server.db", "daemon.db"} {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		}
		if err := sqlitecheck.Check(path); err != nil {
			return err
		}
	}
	return sqlitecheck.ProbeWrite(dir)
}

func IsLoopbackOrigin(raw string) bool {
	const prefix = "http://127.0.0.1:"
	if !strings.HasPrefix(raw, prefix) {
		return false
	}
	port, err := strconv.Atoi(strings.TrimPrefix(raw, prefix))
	return err == nil && port > 0 && port <= 65535 && raw == prefix+strconv.Itoa(port)
}

func (i *Instance) VerifyServer(ctx context.Context) error {
	return i.serverRequest(ctx, false)
}

func (i *Instance) configHash() (string, error) {
	path := filepath.Join(i.Home, "config", "server.json")
	if err := privatefs.CheckDirectory(filepath.Dir(path)); err != nil {
		return "", err
	}
	f, err := privatefs.Open(path, os.O_RDONLY, false)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, io.LimitReader(f, (1024*1024)+1))
	if err != nil {
		return "", err
	}
	if size > 1024*1024 {
		return "", errors.New("managed config exceeds size limit")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
