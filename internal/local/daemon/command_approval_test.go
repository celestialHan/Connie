package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

func TestRouterApprovalPasskeyIsBoundToOneCommand(t *testing.T) {
	a, ctx := approvalFixture(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := cbor.Marshal(map[int]any{
		1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32)),
	})
	if err != nil {
		t.Fatal(err)
	}
	credentialID := []byte("fixture-passkey")
	a.owner.credential = []webauthn.Credential{{ID: credentialID, PublicKey: publicKey}}
	command := func(id string) *routerCommandApproval {
		return &routerCommandApproval{ID: id, ctx: ctx, answer: make(chan bool, 1)}
	}
	first, second := command("first"), command("second")
	a.pending["space-a"], a.pending["space-b"] = first, second
	call := func(space, id, action string, credential json.RawMessage, want int) any {
		t.Helper()
		out, status := a.control(space, routerApprovalAction{ID: id, Action: action, Credential: credential})
		if status != want {
			t.Fatalf("action %s returned %d instead of %d: %v", action, status, want, out)
		}
		return out
	}
	start := call("space-a", first.ID, "approve_begin", nil, 200).(*protocol.CredentialAssertion)
	other := call("space-b", second.ID, "approve_begin", nil, 200).(*protocol.CredentialAssertion)
	retried := call("space-a", first.ID, "approve_begin", nil, 200).(*protocol.CredentialAssertion)
	if start.Response.Challenge.String() == other.Response.Challenge.String() ||
		start.Response.Challenge.String() != retried.Response.Challenge.String() {
		t.Fatal("challenge reused across commands or replaced for the same command")
	}

	call("space-a", first.ID, "approve_finish", nil, 403)
	unverified := approvalAssertion(t, key, credentialID, start.Response.Challenge.String(), "http://localhost:8787", 0x01)
	call("space-a", first.ID, "approve_finish", unverified, 403)
	wrongOrigin := approvalAssertion(t, key, credentialID, start.Response.Challenge.String(), "http://localhost:9999", 0x05)
	call("space-a", first.ID, "approve_finish", wrongOrigin, 403)
	valid := approvalAssertion(t, key, credentialID, start.Response.Challenge.String(), "http://localhost:8787", 0x05)
	call("space-b", second.ID, "approve_finish", valid, 403)
	call("space-a", second.ID, "approve_finish", valid, 410)
	call("space-a", first.ID, "approve_finish", valid, 200)
	select {
	case approved := <-first.answer:
		if !approved {
			t.Fatal("valid assertion was rejected")
		}
	default:
		t.Fatal("valid assertion did not release the waiting command")
	}
	call("space-a", first.ID, "approve_finish", valid, 410)
	select {
	case <-second.answer:
		t.Fatal("a different command received an answer")
	default:
	}
}

func TestRouterPasskeyEnrollmentRequiresTerminalCode(t *testing.T) {
	a, ctx := approvalFixture(t)
	a.pending["space"] = &routerCommandApproval{ID: "command", ctx: ctx}
	code, err := PrepareRouterPasskeySetup(filepath.Dir(filepath.Dir(a.setupPath)))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := os.ReadFile(a.setupPath)
	if err != nil || bytes.Contains(grant, []byte(code)) {
		t.Fatal("setup grant contains the plaintext code or could not be read")
	}
	action := routerApprovalAction{Action: "setup_begin", ID: "command", Code: string(grant)}
	if _, status := a.control("space", action); status != 403 {
		t.Fatalf("accepted the stored setup grant as a code: %d", status)
	}
	action.Code = code
	registration, status := a.control("space", action)
	if status != 200 {
		t.Fatalf("valid setup code was rejected: %d", status)
	}
	if _, status := a.control("space", action); status != 403 {
		t.Fatalf("accepted a setup code twice: %d", status)
	}
	options := registration.(object)
	challenge := options["publicKey"].(protocol.PublicKeyCredentialCreationOptions).Challenge.String()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := cbor.Marshal(map[int]any{
		1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32)),
	})
	if err != nil {
		t.Fatal(err)
	}
	id := []byte("new-passkey")
	rpID := sha256.Sum256([]byte("localhost"))
	authenticator := append(rpID[:], 0x45, 0, 0, 0, 0)
	authenticator = append(authenticator, make([]byte, 16)...)
	authenticator = append(authenticator, 0, byte(len(id)))
	authenticator = append(authenticator, id...)
	authenticator = append(authenticator, publicKey...)
	attestation, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": authenticator})
	if err != nil {
		t.Fatal(err)
	}
	client, err := json.Marshal(object{"type": "webauthn.create", "challenge": challenge, "origin": "http://localhost:8787"})
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	raw, err := json.Marshal(object{"id": encode(id), "rawId": encode(id), "type": "public-key",
		"response": object{"clientDataJSON": encode(client), "attestationObject": encode(attestation)}})
	if err != nil {
		t.Fatal(err)
	}
	finish := routerApprovalAction{Action: "setup_finish", ID: "command", Registration: options["registration_id"].(string), Credential: raw}
	if _, status := a.control("space", finish); status != 200 {
		t.Fatalf("valid enrollment failed: %d", status)
	}
	if len(a.owner.credential) != 1 || !bytes.Equal(a.owner.credential[0].ID, id) {
		t.Fatal("the registered credential was not stored")
	}
}

func approvalFixture(t *testing.T) (*routerApprovals, context.Context) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, subdir := range []string{"run", "config"} {
		if err := os.Mkdir(filepath.Join(home, subdir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	a := newRouterApprovals(home, "http://127.0.0.1:8787", "fixture-owner")
	if a == nil {
		t.Fatal("could not initialize WebAuthn")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	return a, ctx
}

func approvalAssertion(t *testing.T, key *ecdsa.PrivateKey, credentialID []byte, challenge, origin string, flags byte) json.RawMessage {
	t.Helper()
	encode := base64.RawURLEncoding.EncodeToString
	data, err := json.Marshal(object{"type": "webauthn.get", "challenge": challenge, "origin": origin})
	if err != nil {
		t.Fatal(err)
	}
	rpID := sha256.Sum256([]byte("localhost"))
	authenticator := append(rpID[:], flags, 0, 0, 0, 0)
	clientHash := sha256.Sum256(data)
	digest := sha256.Sum256(append(authenticator, clientHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(object{"id": encode(credentialID), "rawId": encode(credentialID), "type": "public-key",
		"response": object{"clientDataJSON": encode(data), "authenticatorData": encode(authenticator), "signature": encode(signature)}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
