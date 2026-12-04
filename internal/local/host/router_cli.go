package host

import (
	"crypto/subtle"

	"connie/internal/local/identity"
	"connie/internal/local/ipc"
)

func (r *Runtime) ConfigureRouterSocket(socket string) {
	r.routerSocket = socket
}

func (r *Runtime) routerShellEnvLocked(b *binding, env []string) []string {
	if r.routerSocket == "" || b.proof.Space == "" {
		return env
	}
	b.routerSessionKey = identity.ID()
	return append(env, ipc.RouterSocketEnv+"="+r.routerSocket, ipc.RouterKeyEnv+"="+b.routerSessionKey)
}

// RouterShellBinding grants access only while this app-server's Router is
// handling an ordinary turn. A replacement gets a different local key.
func (r *Runtime) RouterShellBinding(key string) (Evidence, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if key == "" || r.role != "router" || r.closed {
		return Evidence{}, false
	}
	for _, b := range r.binding {
		if subtle.ConstantTimeCompare([]byte(b.routerSessionKey), []byte(key)) != 1 {
			continue
		}
		if b.rpc == nil || b.closed || b.retired || b.interrupting || b.approvalReview != "" ||
			!b.proof.Verified || !b.proof.Owned || b.proof.Space == "" || b.proof.Claim == "" ||
			(!b.active && !b.startingTurn) {
			return Evidence{}, false
		}
		select {
		case <-b.rpc.Done():
			return Evidence{}, false
		default:
			return b.proof, true
		}
	}
	return Evidence{}, false
}
