package member

import (
	"net/http"
	"strconv"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol/devicerpc"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
	"connie/internal/server/service/push"
)

type Connector struct {
	pair     *devicerpc.Pairing
	coord    coordination.Service
	sessions push.Service
}

func NewConnector(pair *devicerpc.Pairing, coord coordination.Service, sessions push.Service) Connector {
	return Connector{pair: pair, coord: coord, sessions: sessions}
}

// ConnectDaemon verifies the bootstrap identity and negotiates the optional
// device and event protocols before the HTTP connection is upgraded.
func (d Connector) ConnectDaemon(c *model.CollabInput, r *http.Request, headers http.Header) (push.Session, error) {
	if d.coord == nil || d.sessions == nil {
		return nil, model.Forbidden
	}
	d.coord.PrepareConnection(c)
	daemon := c.Params["daemon"]
	if c.Secret == "" || jsonx.Str(c.Auth, "role") != "daemon" || daemon != jsonx.Str(c.Auth, "daemon_id") {
		return nil, model.Forbidden
	}
	var expires int64
	if jsonx.Has(c.Auth, "expires_at") {
		expires = jsonx.Num(c.Auth, "expires_at")
		if expires <= c.Now {
			d.sessions.ForgetLoss(daemon)
			return nil, model.Forbidden
		}
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		len(r.Header.Values("Sec-WebSocket-Protocol")) != 0 {
		return nil, model.Invalid
	}
	var channel *devicerpc.Channel
	if pair := d.pair; pair != nil && pair.Daemon == daemon && jsonx.Str(c.Auth, "owner_id") == "local-user" {
		if client := r.Header.Get(devicerpc.Header); devicerpc.ValidNonce(client) {
			server := devicerpc.Nonce()
			channel = pair.Channel(client, server)
			headers.Set(devicerpc.Header, server)
		}
	}
	session := d.sessions.NewSession(daemon, expires, channel)
	if r.Header.Get(devicerpc.EventProtocolHeader) == devicerpc.LegacyEventPing {
		session.EnableNotifications()
		headers.Set(devicerpc.EventProtocolHeader, devicerpc.LegacyEventPing)
		after, err := strconv.ParseInt(r.Header.Get(devicerpc.EventAfterHeader), 10, 64)
		if err == nil && after >= 0 && (r.Header.Get(devicerpc.Header) == "" || channel != nil) {
			session.EnableStream(c.Secret, after, d.coord.ReadEvents)
			headers.Set(devicerpc.EventProtocolHeader, devicerpc.EventStream)
		}
	}
	return session, nil
}
