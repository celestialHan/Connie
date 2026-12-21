package runtime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"connie/internal/identity"
	"connie/internal/infra/privatefs"
	"connie/internal/infra/process"
	"connie/internal/infra/sqlitecheck"
	"connie/internal/ipc"
)

func (i *Instance) Status(ctx context.Context) (map[string]any, error) {
	result := map[string]any{"state": "stopped", "runtime": "go"}
	if i.Port == 0 {
		return result, nil
	}
	result["port"], result["url"], result["host_mode"] = i.Port, "http://localhost:"+strconv.Itoa(i.Port)+"/workbench/", i.Mode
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

func (i *Instance) VerifyServer(ctx context.Context) error {
	return i.serverRequest(ctx, false)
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
