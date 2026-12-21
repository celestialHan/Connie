package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"connie/internal/infra/privatefs"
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
	Server  *Component `json:"server,omitempty"`
	Daemon  *Component `json:"daemon,omitempty"`
	Home    string     `json:"-"`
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

func (i *Instance) prepare() error {
	if err := privatefs.EnsureDirectory(i.Home); err != nil {
		return err
	}
	for _, subdir := range []string{"run", "config", "data", "logs", "router-home", "router-work", "worker-home", "data/message-attachments", "data/workspace"} {
		if err := privatefs.EnsureDirectory(filepath.Join(i.Home, subdir)); err != nil {
			return err
		}
	}
	return nil
}

func (i *Instance) manifest() string { return filepath.Join(i.Home, "run", "instance.json") }

func (i *Instance) Origin() string { return "http://127.0.0.1:" + strconv.Itoa(i.Port) }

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
		(saved.Mode != "real" && saved.Mode != "mock") {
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

func IsLoopbackOrigin(raw string) bool {
	const prefix = "http://127.0.0.1:"
	if !strings.HasPrefix(raw, prefix) {
		return false
	}
	port, err := strconv.Atoi(strings.TrimPrefix(raw, prefix))
	return err == nil && port > 0 && port <= 65535 && raw == prefix+strconv.Itoa(port)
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
