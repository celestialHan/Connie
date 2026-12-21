package auth

import (
	"context"

	"connie/internal/infra/jsonx"
)

type Request struct {
	Action     string `json:"action"`
	Nonce      string `json:"nonce,omitempty"`
	Credential string `json:"credential,omitempty"`
}

func (g *googleLogin) Handle(ctx context.Context, session string, req Request) (jsonx.Object, int) {
	switch req.Action {
	case "status":
		return jsonx.Object{"authenticated": g.active(session)}, 200
	case "begin":
		nonce := g.begin()
		if nonce == "" {
			return jsonx.Object{"code": "busy"}, 429
		}
		return jsonx.Object{"client_id": g.ClientID, "nonce": nonce}, 200
	case "finish":
		issued := g.finish(ctx, req.Nonce, req.Credential)
		if issued == "" {
			return jsonx.Object{"code": "login_denied"}, 403
		}
		return jsonx.Object{"session": issued}, 200
	case "renew":
		active, err := g.renew(session)
		if err != nil {
			return jsonx.Object{"code": "login_unavailable"}, 503
		}
		return jsonx.Object{"authenticated": active}, 200
	case "logout":
		if g.logout(session) != nil {
			return jsonx.Object{"code": "login_unavailable"}, 503
		}
		return jsonx.Object{"authenticated": false}, 200
	default:
		return jsonx.Object{"code": "invalid_request"}, 400
	}
}
