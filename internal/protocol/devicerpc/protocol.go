// Package devicerpc defines the bounded workbench protocol carried by an
// outbound Daemon connection. It has no access to CLI or local IPC commands.
package devicerpc

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"time"

	"connie/internal/infra/privatefs"
)

const (
	EventProtocolHeader = "X-Connie-Work"
	LegacyEventPing     = "work-v1"
	EventAfterHeader    = "X-Connie-Events-After"
	EventStream         = "events-v2"
	Header              = "X-Connie-Device-V1"
	Timeout             = 15 * time.Second
	MaxPending          = 16
	MaxRequest          = 64 << 10
	MaxResponse         = 2 << 20
)

// Pairing is independent of the presence bearer. Each side has a private copy.
type Pairing struct {
	Daemon string `json:"daemon_id"`
	Origin string `json:"origin"`
	Key    string `json:"key"`
	Google bool   `json:"google"`
	// Only the device's own copy can grant remote capabilities.
	Allow []string `json:"allow,omitempty"`
}

func Path(home string) string { return filepath.Join(home, "config", "workbench-device.json") }

func Load(home string) (*Pairing, error) {
	var p Pairing
	if err := privatefs.ReadJSON(Path(home), &p); err != nil {
		return nil, err
	}
	u, err := url.Parse(p.Origin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		p.Daemon == "" || !ValidNonce(p.Key) {
		return nil, errors.New("invalid device pairing")
	}
	local := u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"
	if !(local && u.Scheme == "http" && u.Port() != "" || p.Google && u.Scheme == "https") {
		return nil, errors.New("untrusted device origin")
	}
	return &p, nil
}

func Nonce() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func ValidNonce(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

type Request struct {
	Events        json.RawMessage `json:"events,omitempty"`
	ID            uint64          `json:"id"`
	Deadline      int64           `json:"deadline"`
	OwnerVerified bool            `json:"owner_verified,omitempty"`
	Method        string          `json:"method"`
	Space         string          `json:"space_id,omitempty"`
	Session       string          `json:"session_id,omitempty"`
	Approval      json.RawMessage `json:"approval,omitempty"`
	Settings      json.RawMessage `json:"settings,omitempty"`
	Revision      string          `json:"revision,omitempty"`
}

type Response struct {
	ID     uint64          `json:"id"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// Both sides contribute fresh nonces. A captured frame cannot cross a reconnect,
// change direction, device or login policy. Request IDs increase in wire order.
type Channel struct {
	aead              cipher.AEAD
	request, response []byte
}

func (p *Pairing) Channel(client, server string) *Channel {
	if p == nil || !ValidNonce(client) || !ValidNonce(server) || !ValidNonce(p.Key) {
		return nil
	}
	key, _ := hex.DecodeString(p.Key)
	block, _ := aes.NewCipher(key)
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil
	}
	binding, _ := json.Marshal([]any{Header, p.Daemon, p.Origin, p.Google, client, server})
	return &Channel{aead: aead, request: append([]byte{1}, binding...), response: append([]byte{2}, binding...)}
}

func (c *Channel) EncodeRequest(req Request) ([]byte, error) {
	return c.seal(req, c.request, MaxRequest)
}

func (c *Channel) EncodeResponse(resp Response) ([]byte, error) {
	return c.seal(resp, c.response, MaxResponse)
}

func (c *Channel) seal(value any, binding []byte, limit int) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil || len(raw)+c.aead.Overhead() > limit {
		return nil, errors.New("invalid device frame")
	}
	return c.aead.Seal(nil, nil, raw, binding), nil
}

func (c *Channel) DecodeRequest(frame []byte, last uint64) (Request, error) {
	var req Request
	raw, err := c.aead.Open(nil, nil, frame, c.request)
	if err != nil || json.Unmarshal(raw, &req) != nil || req.ID <= last {
		return Request{}, errors.New("invalid device request")
	}
	return req, nil
}

func (c *Channel) DecodeResponse(frame []byte) (Response, error) {
	var resp Response
	raw, err := c.aead.Open(nil, nil, frame, c.response)
	if err != nil || json.Unmarshal(raw, &resp) != nil || resp.ID == 0 || (resp.Status != 200 && (resp.Status < 400 || resp.Status > 599)) {
		return Response{}, errors.New("invalid device response")
	}
	return resp, nil
}
