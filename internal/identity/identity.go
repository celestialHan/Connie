package identity

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"connie/internal/infra/privatefs"
)

type Identity struct {
	Version int    `json:"schema_version"`
	User    string `json:"user"`
	Control string `json:"control"`
	Daemon  string `json:"daemon_id"`
}

func Read(home string) (Identity, error) {
	var identity Identity
	dir := filepath.Join(home, "config")
	if err := privatefs.CheckDirectory(dir); err != nil {
		return identity, err
	}
	f, err := privatefs.Open(filepath.Join(dir, "identity.json"), os.O_RDONLY, false)
	if err != nil {
		return identity, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, 8192)).Decode(&identity)
	if err == nil && (identity.Version != 1 || identity.User == "" || identity.Control == "" || identity.User == identity.Control || identity.Daemon == "") {
		err = errors.New("invalid managed identity")
	}
	return identity, err
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// ValidID checks syntax only. Ownership must be verified by the caller.
func ValidID(id string) bool { return identifier.MatchString(id) }

func ID() string {
	var data [16]byte
	if _, err := io.ReadFull(rand.Reader, data[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(data[:])
}

func Create(home string) (Identity, error) {
	identity := Identity{Version: 1, User: ID() + ID(), Control: ID() + ID(), Daemon: "local-" + ID()[:24]}
	return identity, privatefs.WriteJSON(filepath.Join(home, "config", "identity.json"), identity)
}
