package collab

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"connie/internal/infra/privatefs"
	"connie/internal/serverapi"
)

var bindingHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (conn connection) userCommand(cmd Request) (map[string]any, error) {
	name, home, v := cmd.Name, cmd.Home, cmd.Options
	switch name {
	case "login":
		if _, err := conn.get(serverapi.Route("approvals")); err != nil {
			return nil, err
		}
		if err := os.Mkdir(home, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
		if err := privatefs.WriteJSON(filepath.Join(home, "user.json"), userSession{conn.origin, conn.token}); err != nil {
			return nil, err
		}
		return map[string]any{"state": "authenticated"}, nil
	case "approvals list":
		return conn.get(serverapi.Route("approvals"))
	default:
		if !bindingHash.MatchString(v["binding-hash"]) {
			return nil, flag.ErrHelp
		}
		return conn.post(v["request-id"], serverapi.Route("approvals", cmd.Positional[0]), map[string]any{"binding_hash": v["binding-hash"], "decision": strings.TrimPrefix(name, "approvals ")})
	}
}
