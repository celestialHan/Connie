package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"connie/internal/identity"
	"connie/internal/infra/privatefs"
	"connie/internal/protocol/devicerpc"
)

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

// Called under the lifecycle lock. Changing the target or login policy requires
// both processes to restart with the new pairing.
func (i *Instance) pairWorkbench(daemon string, active bool) error {
	_, err := os.Lstat(filepath.Join(i.Home, "config", "google.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	google := err == nil
	pair, err := devicerpc.Load(i.Home)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if pair != nil && pair.Daemon == daemon && pair.Origin == i.Origin() && pair.Google == google {
		return nil
	}
	if pair != nil && strings.HasPrefix(pair.Origin, "https://") {
		return errors.New("cannot replace a remote device pairing with a managed instance")
	}
	if active {
		return errors.New("stop the managed instance before changing workbench pairing")
	}
	return privatefs.WriteJSON(devicerpc.Path(i.Home), devicerpc.Pairing{
		Daemon: daemon, Origin: i.Origin(), Key: devicerpc.Nonce(), Google: google,
	})
}
