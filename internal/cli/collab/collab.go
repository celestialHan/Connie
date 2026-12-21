package collab

import (
	"context"
	"errors"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"connie/internal/identity"
	"connie/internal/ipc"
	"connie/internal/runtime"
	"connie/internal/serverapi"
)

type Request struct {
	Name, Home, Role string
	Options          map[string]string
	Positional       []string
	ackMore          []string
}

func Execute(ctx context.Context, cmd Request, newClient func(origin string) (*serverapi.HTTP, error)) (map[string]any, error) {
	name := cmd.Name
	// Each watch iteration resolves the current Agent session independently.
	cmd.Options = maps.Clone(cmd.Options)
	v := cmd.Options
	if name == "send" {
		if err := validateSend(v); err != nil {
			return nil, err
		}
	}
	workerSocket, workerKey := os.Getenv(ipc.WorkerSocketEnv), os.Getenv(ipc.WorkerKeyEnv)
	if workerSocket != "" || workerKey != "" {
		return executeControlled(ctx, cmd, workerSocket, workerKey)
	}
	routerSocket, routerKey := os.Getenv(ipc.RouterSocketEnv), os.Getenv(ipc.RouterKeyEnv)
	if name == "inbox" && v["session"] == "" && (routerSocket != "" || routerKey != "" || os.Getenv("CONNIE_ROUTER_TOKEN") != "") {
		cmd.Role = "router"
	}
	current, loadErr := runtime.Load(cmd.Home)
	origin := os.Getenv("CONNIE_SERVER")
	if origin == "" && loadErr == nil && current.Port != 0 {
		origin = current.Origin()
	}
	local := loadErr == nil && current.Daemon != nil && origin == current.Origin()
	routerSession := routerKey != "" && filepath.IsAbs(routerSocket)
	if name == "send" {
		// A private Worker reply must never fall back to the Router identity.
		if v["target"] == "user" && v["reply-to"] != "" {
			id := sendSessionID()
			if !local || routerSocket != "" || routerKey != "" || !serverapi.ValidID(id) {
				return nil, flag.ErrHelp
			}
			request := sessionRequest(cmd)
			request.Session = id
			return callSession(ctx, current, request)
		}
		if local && (v["target"] == "" || v["target"] == "router") {
			if id := sendSessionID(); serverapi.ValidID(id) {
				if _, err := sendRole(v["target"], true, routerSession); err != nil {
					return nil, err
				}
				request := sessionRequest(cmd)
				request.Session = id
				result, err := callSession(ctx, current, request)
				var fault *ipc.ResponseError
				// A token-based send is safe only if no session handled this request.
				if !errors.As(err, &fault) || fault.Code != "session_unbound" || fault.Status != 404 {
					return result, err
				}
			}
		}
		var err error
		cmd.Role, err = sendRole(v["target"], false, routerSession)
		if err != nil {
			return nil, err
		}
	}
	managedRouter := cmd.Role == "router" && (routerSocket != "" || routerKey != "")
	token := os.Getenv("CONNIE_" + strings.ToUpper(cmd.Role) + "_TOKEN")
	if resolveLocalSession(name, cmd.Role, token, v) {
		if !local {
			return nil, errors.New("local daemon required")
		}
		return callSession(ctx, current, sessionRequest(cmd))
	}
	conn := connection{origin: origin, token: token}
	if cmd.Role == "user" {
		if err := conn.userCredentials(ctx, cmd.Home, current, name); err != nil {
			return nil, err
		}
	}
	if managedRouter {
		if routerKey == "" || !filepath.IsAbs(routerSocket) {
			return nil, errors.New("Router session connection required")
		}
		conn.managedRouter = true
		conn.send = routerSender(ctx, routerSocket, routerKey)
	} else if err := conn.connect(ctx, name, newClient); err != nil {
		return nil, err
	}
	if cmd.Role == "user" {
		return conn.userCommand(cmd)
	}
	return conn.roleCommand(ctx, cmd)
}

func validateSend(v map[string]string) error {
	target := v["target"]
	if v["text"] == "" || v["reply-to"] != "" && !serverapi.ValidID(v["reply-to"]) ||
		target != "" && (!serverapi.ValidID(target) || strings.HasPrefix(target, "cs_")) {
		return flag.ErrHelp
	}

	return nil
}

func sendRole(target string, bound, routerSession bool) (string, error) {
	worker := bound || os.Getenv("CONNIE_WORKER_TOKEN") != ""
	router := os.Getenv("CONNIE_ROUTER_TOKEN") != "" || routerSession
	switch target {
	case "":
		if !worker || router {
			return "", flag.ErrHelp
		}
		return "worker", nil
	case "router":
		if !worker {
			return "", flag.ErrHelp
		}
		return "worker", nil
	default:
		if !router {
			return "", flag.ErrHelp
		}
		return "router", nil
	}
}

// A partial managed session must never fall back to a user or role token.
func executeControlled(ctx context.Context, cmd Request, workerSocket, workerKey string) (map[string]any, error) {
	name := cmd.Name
	if !filepath.IsAbs(workerSocket) || workerKey == "" || os.Getenv(ipc.RouterKeyEnv) != "" || os.Getenv(ipc.RouterSocketEnv) != "" {
		return nil, errors.New("invalid managed Worker connection")
	}
	switch name {
	case "inbox", "context", "send", "report":
		request := sessionRequest(cmd)
		if name == "send" && request.RequestID == "" {
			request.RequestID = identity.ID()
		}
		return ipc.CallWorker(ctx, workerSocket, workerKey, request)
	default:
		return nil, errors.New("command unavailable in a managed Worker session")
	}
}
