package identity

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
)

const origin = "http://localhost:8787"

func encode(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func jsonData(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func authData(flags byte) []byte {
	rp := sha256.Sum256([]byte("localhost"))
	return append(rp[:], flags, 0, 0, 0, 0)
}

func clientData(t *testing.T, kind, challenge, site string) []byte {
	return jsonData(t, map[string]any{"type": "webauthn." + kind, "challenge": challenge, "origin": site, "crossOrigin": false})
}

type testKey struct {
	id  []byte
	key *ecdsa.PrivateKey
}

func (k testKey) assertion(t *testing.T, challenge, site string, flags byte) *Proof {
	t.Helper()
	data := authData(flags)
	client := clientData(t, "get", challenge, site)
	hash := sha256.Sum256(client)
	digest := sha256.Sum256(append(data, hash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, k.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return &Proof{Challenge: challenge, Credential: jsonData(t, map[string]any{
		"id": encode(k.id), "rawId": encode(k.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": encode(client), "authenticatorData": encode(data), "signature": encode(sig)},
	})}
}

func (k testKey) registration(t *testing.T, challenge string) []byte {
	t.Helper()
	xy := k.key.PublicKey
	pub, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: xy.X.FillBytes(make([]byte, 32)), -3: xy.Y.FillBytes(make([]byte, 32))})
	if err != nil {
		t.Fatal(err)
	}
	auth := append(authData(0x45), make([]byte, 16)...)
	auth = binary.BigEndian.AppendUint16(auth, uint16(len(k.id)))
	auth = append(auth, k.id...)
	auth = append(auth, pub...)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": auth})
	if err != nil {
		t.Fatal(err)
	}
	return jsonData(t, map[string]any{"id": encode(k.id), "rawId": encode(k.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": encode(clientData(t, "create", challenge, origin)), "attestationObject": encode(att)}})
}

func registerTestKey(t *testing.T, home string) testKey {
	t.Helper()
	if err := os.Mkdir(filepath.Join(home, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k := testKey{[]byte(ID()), key}
	token := ID()
	done := make(chan struct{}, 1)
	handler, err := enrollmentHandler(t.Context(), home, origin, token, done)
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, secret, site string, body []byte, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, origin+path, bytes.NewReader(body))
		req.Header.Set("Origin", site)
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d", path, w.Code, status)
		}
		return w.Body.Bytes()
	}
	post("/begin", "", origin, nil, 403)
	post("/begin", token, "http://localhost:1234", nil, 403)
	var opts struct{ PublicKey struct{ Challenge string } }
	if err := json.Unmarshal(post("/begin", token, origin, nil, 200), &opts); err != nil {
		t.Fatal(err)
	}
	credential := k.registration(t, opts.PublicKey.Challenge)
	post("/finish", "wrong", origin, credential, 403)
	post("/finish", token, origin, credential, 204)
	post("/finish", token, origin, credential, 409)
	if len(done) != 1 {
		t.Fatal("expected one registration")
	}
	return k
}

func TestPasskeyOperationBinding(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keys := NewApprovalKeys(home, "http://127.0.0.1:8787")
	op := Operation{"space", "approve", "pending", "req", "binding"}
	if _, err := keys.Verify(op, nil); !errors.Is(err, ErrNotEnrolled) {
		t.Fatal(err)
	}
	k := registerTestKey(t, home)
	begin := func() string {
		opts, err := keys.Verify(op, nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Response.UserVerification != "required" || opts.Response.RelyingPartyID != "localhost" {
			t.Fatal("weak options")
		}
		return encode(opts.Response.Challenge)
	}
	deny := func(other Operation, p *Proof) {
		t.Helper()
		if _, err := keys.Verify(other, p); !errors.Is(err, ErrInvalidProof) {
			t.Fatal("expected denial", err)
		}
	}
	for _, field := range []string{"space", "action", "id", "request", "binding"} {
		other := op
		switch field {
		case "space":
			other.Space = "other"
		case "action":
			other.Action = "approve_session"
		case "id":
			other.ID = "different"
		case "request":
			other.Request = "other"
		case "binding":
			other.Binding = "changed"
		}
		proof := k.assertion(t, begin(), origin, 5)
		deny(other, proof)
		deny(op, proof)
	}
	deny(op, k.assertion(t, begin(), origin, 1))
	deny(op, k.assertion(t, begin(), "http://localhost:8788", 5))
	invalid := k.assertion(t, begin(), origin, 5)
	invalid.Credential = []byte("{}")
	deny(op, invalid)
	challenge := begin()
	stale := keys.pending[challenge]
	stale.until = time.Now().Add(-time.Minute)
	keys.pending[challenge] = stale
	deny(op, k.assertion(t, challenge, origin, 5))
	proof := k.assertion(t, begin(), origin, 5)
	var success atomic.Int32
	var group sync.WaitGroup
	for range 6 {
		group.Go(func() {
			if opts, err := keys.Verify(op, proof); err == nil && opts == nil {
				success.Add(1)
			}
		})
	}
	group.Wait()
	if success.Load() != 1 {
		t.Fatalf("allowed %d concurrent decisions", success.Load())
	}
	deny(op, proof)
}
