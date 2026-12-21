package servertest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/model"
	imservice "connie/internal/server/service/im"
)

const feishuTestKey = "example-encrypt-key"
const feishuPlain = `{"schema":"2.0","header":{"event_id":"ev-1","event_type":"im.message.receive_v1","app_id":"cli_test","tenant_key":"tenant-1","token":"test-token","create_time":"1700000000000"},"event":{"sender":{"sender_type":"user","tenant_key":"tenant-1","sender_id":{"open_id":"ou_test"}},"message":{"message_id":"om_1","content":"hello","create_time":1700000000000},"sample":-1.25e+2}}`

// Independently generated with Node crypto, following event.Signature and
// EventDecrypt at https://raw.githubusercontent.com/larksuite/oapi-sdk-go/v3_main/event/event.go
// and VerifySign at https://raw.githubusercontent.com/larksuite/oapi-sdk-go/v3_main/event/dispatcher/dispatcher.go
// IV is 01..10 (hex). The CBC
// plaintext has literal prefix: and suffix around the JSON before padding.
const feishuCipher = `{"encrypt":"AQIDBAUGBwgJCgsMDQ4PEM1yAZvmB25Q60OKv5+brGvijkDo+nVUV5PhS5410NZ9/B9LjtnPIsQX3bCJNDkcVIfbi/1gtcQl2x43iDIVJg30l3p1PIw6Iaj6uz8OWBilYE7ffkH9eULiw4npmPMRUu0mh0HCf1heIx5zOloRz5u/xFv4Ck4lQYWW7M7ajFX0fL37N5zySRuDXgzB1Bxjbk4wmYL6RO+rIesDfJuoXrEJ7pB5FfNgCRR0vK6P8zl5KGaAop8Ga4rB/K7HNf1/GP4LqVQr4fd5qYFECxQRzVtms9xsJDH9xa3y2PKOteP0TEtVYwHo9rBt8rpXolWgkuqLacu3EwaFG0lSxie5D340RnsXDVF85sEzKBi7mrJ1m039VyzsxbnaB+TKRFA4knYbVPLkAQJy4nI1gHLs6QBeA1SNWz/0whXW+9jUFGeKG6wvEPJHhynTDNYeP2g42YUG+lw4LI1T4vpGO+cc/kSrffz5MnVvxjW8FU7AVX8tJtQ4H6AxT0y6is2ci9q1E8qZJrNEekATyRCZaCrKS6A="}`
const feishuTestStamp = "1700000000"

func feishuRequest(body, stamp, nonce, sig string) *http.Request {
	r := httptest.NewRequest("POST", "/feishu", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if stamp != "" {
		r.Header.Set("X-Lark-Request-Timestamp", stamp)
		r.Header.Set("X-Lark-Request-Nonce", nonce)
		if sig == "" {
			sum := sha256.Sum256([]byte(stamp + nonce + feishuTestKey + body))
			sig = hex.EncodeToString(sum[:])
		}
		r.Header.Set("X-Lark-Signature", sig)
	}
	return r
}

func feishuTestServer(t *testing.T, now *time.Time, resolver FeishuConfirmationResolver) *testServer {
	t.Helper()
	app := FeishuApp{EncryptKey: feishuTestKey, VerificationToken: "test-token", TenantKey: "tenant-1",
		InitiatorOpenIDs: []string{"ou_test"}}
	return newTestServer(t, Options{
		Now: func() time.Time { return *now }, FeishuConfirmations: resolver,
		FeishuTargetRegistered: func(executor, agent string) bool { return executor == "pc-1" && agent == "codex-1" },
		FeishuApps:             map[string]FeishuApp{"cli_test": app, "cli_other": app},
	})
}

func TestFeishuKnownVectorsAndDurableReplay(t *testing.T) {
	now := time.Unix(1700000000, 0)
	r := feishuTestServer(t, &now, nil)
	const cipherSig = "a90b2f6e34aed37f94c5424b88aafd99f7aefd322591ef085ea755ea6b03face"
	const plainSig = "92d5fbfdbd957da5284d6f95c04d6b65386b77da6d9dc48f42303c938357db26"
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(feishuCipher+"\n", feishuTestStamp, "cipher1", cipherSig)); err != forbidden {
		t.Fatalf("mutation of signed ciphertext wrapper: %v", err)
	}
	for _, v := range []struct{ body, nonce, sig string }{
		{feishuPlain, "plain1", plainSig}, {feishuCipher, "cipher1", cipherSig},
	} {
		out, err := r.app.VerifyFeishu("cli_test", feishuRequest(v.body, feishuTestStamp, v.nonce, v.sig))
		if err != nil || out.ActorOpenID != "ou_test" || out.EventID != "ev-1" || out.MessageID != "om_1" ||
			out.MessageContent != "hello" || out.TenantKey != "tenant-1" || out.AppID != "cli_test" {
			t.Fatalf("known vector: %+v %v", out, err)
		}
	}
	r.reopen()
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(feishuCipher, feishuTestStamp, "cipher1", cipherSig)); err != conflict {
		t.Fatalf("replay after restart: %v", err)
	}
	other := strings.ReplaceAll(feishuPlain, "cli_test", "cli_other")
	if _, err := r.app.VerifyFeishu("cli_other", feishuRequest(other, feishuTestStamp, "cipher1", "")); err != nil {
		t.Fatalf("nonce should be scoped to the app: %v", err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			_, err := r.app.VerifyFeishu("cli_test", feishuRequest(feishuPlain, feishuTestStamp, "race", ""))
			results <- err
		})
	}
	wg.Wait()
	a, b := <-results, <-results
	if !((a == nil && b == model.Conflict) || (b == nil && a == model.Conflict)) {
		t.Fatalf("concurrent nonce outcomes: %v, %v", a, b)
	}
	now = now.Add(imservice.Window)
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(feishuPlain, feishuTestStamp, "plain1", plainSig)); err != conflict {
		t.Fatalf("nonce still reserved at inclusive window edge: %v", err)
	}
	now = now.Add(time.Second)
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(feishuPlain, "1700000301", "plain1", "")); err != nil {
		t.Fatalf("nonce reuse outside window with fresh signature: %v", err)
	}
}

func TestFeishuRejectsInvalidDeliveries(t *testing.T) {
	now := time.Unix(1700000000, 0)
	r := feishuTestServer(t, &now, nil)
	mac := hmac.New(sha256.New, []byte(feishuTestKey))
	mac.Write([]byte(feishuTestStamp + "once" + feishuPlain))
	for _, tc := range []struct {
		name, body, stamp, nonce, sig string
		want                          error
	}{
		{"hmac", feishuPlain, feishuTestStamp, "once", hex.EncodeToString(mac.Sum(nil)), model.Forbidden},
		{"stale", feishuPlain, "1699999699", "once", "", model.Forbidden},
		{"future", feishuPlain, "1700000301", "once", "", model.Forbidden},
		{"timestamp junk", feishuPlain, "1700000000.0", "once", "", model.Forbidden},
		{"empty nonce", feishuPlain, feishuTestStamp, "", "", model.Forbidden},
		{"joined nonces", feishuPlain, feishuTestStamp, "a,b", "", model.Forbidden},
		{"no signature", feishuPlain, "", "", "", model.Forbidden},
		{"token", strings.ReplaceAll(feishuPlain, "test-token", "bad-token"), feishuTestStamp, "once", "", model.Forbidden},
		{"app", strings.ReplaceAll(feishuPlain, "cli_test", "cli_other"), feishuTestStamp, "once", "", model.Forbidden},
		{"sender tenant", strings.Replace(feishuPlain, `"sender_type":"user","tenant_key":"tenant-1"`, `"sender_type":"user","tenant_key":"tenant-2"`, 1), feishuTestStamp, "once", "", model.Forbidden},
		{"tenant", strings.ReplaceAll(feishuPlain, "tenant-1", "tenant-2"), feishuTestStamp, "once", "", model.Forbidden},
		{"schema", strings.ReplaceAll(feishuPlain, `"2.0"`, `2`), feishuTestStamp, "once", "", model.Invalid},
		{"duplicate", strings.ReplaceAll(feishuPlain, `"app_id":`, `"app_id":"cli_other","app_id":`), feishuTestStamp, "once", "", model.Invalid},
		{"trailing JSON", feishuPlain + "{}", feishuTestStamp, "once", "", model.Invalid},
		{"bad base64", `{"encrypt":"!!"}`, feishuTestStamp, "once", "", model.Invalid},
		{"IV only", `{"encrypt":"AAAAAAAAAAAAAAAAAAAAAA=="}`, feishuTestStamp, "once", "", model.Invalid},
		{"short block", `{"encrypt":"AAAAAAAAAAAAAAAAAAAAAAA="}`, feishuTestStamp, "once", "", model.Invalid},
		{"no JSON", `{"encrypt":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`, feishuTestStamp, "once", "", model.Invalid},
		{"signature before ciphertext parse", `{"encrypt":"!!"}`, feishuTestStamp, "once", strings.Repeat("0", 64), model.Forbidden},
		{"over limit", strings.Repeat(" ", model.MaxEnvelope+1), feishuTestStamp, "once", "", model.TooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := r.app.VerifyFeishu("cli_test", feishuRequest(tc.body, tc.stamp, tc.nonce, tc.sig))
			if err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	req := feishuRequest(feishuPlain, feishuTestStamp, "once", "")
	req.Header.Add("X-Lark-Request-Nonce", "once")
	if _, err := r.app.VerifyFeishu("cli_test", req); err != forbidden {
		t.Fatalf("duplicate header: %v", err)
	}
	req = feishuRequest(strings.Repeat(" ", model.MaxEnvelope+1), feishuTestStamp, "once", "")
	req.ContentLength = -1
	if _, err := r.app.VerifyFeishu("cli_test", req); err != tooLarge {
		t.Fatalf("streaming limit: %v", err)
	}
	if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(feishuPlain, feishuTestStamp, "once", "")); err != nil {
		t.Fatalf("invalid inputs consumed nonce: %v", err)
	}
}

func TestFeishuChallengeAndDefaultHTTPBoundary(t *testing.T) {
	now := time.Unix(1700000000, 0)
	r := feishuTestServer(t, &now, nil)
	challenge := `{"type":"url_verification","token":"test-token","challenge":"quote\"line\n"}`
	for _, req := range []*http.Request{
		feishuRequest(challenge, "", "", ""),
		feishuRequest(challenge, feishuTestStamp, "challenge", ""),
	} {
		out, err := r.app.VerifyFeishu("cli_test", req)
		if err != nil || out.Challenge != "quote\"line\n" || out.EventType != "" || out.Confirmation != nil {
			t.Fatalf("challenge result: %+v %v", out, err)
		}
		if !bytes.Equal(protocol.JSONBytes(Object{"challenge": out.Challenge}), []byte(`{"challenge":"quote\"line\n"}`)) {
			t.Fatal("challenge must be JSON escaped")
		}
	}
	const encrypted = `{"encrypt":"AQIDBAUGBwgJCgsMDQ4PEGsWFSKXQYi/x1LDTuvbSIgwgzftj8gDV4QSJqNzoNjWVt2d+2B1lsL0p4/7U4MaRfW9+zcQUAYgQD2THXiEoaldY0Fb9acUaBbHfR0Q+cGv"}`
	const signature = "b5da96fbec80029772a7632231ef44ad9013feb5105baa53431f2894fcdc9ec4"
	out, err := r.app.VerifyFeishu("cli_test", feishuRequest(encrypted, feishuTestStamp, "cipher-challenge", signature))
	if err != nil || out.Challenge != "cipher-challenge" {
		t.Fatalf("signed encrypted challenge: %+v %v", out, err)
	}
	for _, body := range []string{
		encrypted,
		strings.ReplaceAll(challenge, "test-token", "wrong"),
		strings.Replace(challenge, "{", `{"event":{},`, 1),
		feishuCipher,
	} {
		if _, err := r.app.VerifyFeishu("cli_test", feishuRequest(body, "", "", "")); err != forbidden {
			t.Fatalf("invalid unsigned challenge: %v", err)
		}
	}
	if _, err := r.app.VerifyFeishu("cli_missing", feishuRequest(challenge, "", "", "")); err != notFound {
		t.Fatalf("unconfigured app: %v", err)
	}
	req := feishuRequest(challenge, "", "", "")
	req.Header.Set("X-Lark-Signature", "partial")
	if _, err := r.app.VerifyFeishu("cli_test", req); err != forbidden {
		t.Fatalf("partial signature headers: %v", err)
	}
	w := httptest.NewRecorder()
	r.app.ServeHTTP(w, feishuRequest(feishuPlain, feishuTestStamp, "unused", ""))
	r.expect(w, 404)
}

type feishuResolverFunc func(ctx context.Context, app, tenant, ref string) (FeishuConfirmationBinding, error)

func (f feishuResolverFunc) LookupFeishuConfirmation(ctx context.Context, app, tenant, ref string) (FeishuConfirmationBinding, error) {
	return f(ctx, app, tenant, ref)
}

func feishuDispatch() model.Envelope {
	return model.Envelope{Version: 1, Type: "dispatch", MessageID: "msg-dispatch-2", Payload: Object{
		"task_id": "task-2", "idempotency_key": "key-dispatch-2",
		"content_hash": "b94de3444b4eb3e8352940ec922aea75c58a297921e38dc38fb1a9538f271b1c",
		"source":       Object{"message_ref": "im:original-1"}, "initiator": "ou_test", "authorization_ref": "auth-1",
		"target":      Object{"executor_id": "pc-1", "agent_id": "codex-1", "mode": "create_managed"},
		"instruction": "检查 🧪\nCafe\u0301", "input_artifacts": []any{},
		"constraints": Object{"workdir": "repo", "action_scope": []any{}},
	}}
}

func TestFeishuCardRequiresRegisteredBoundInitiator(t *testing.T) {
	now := time.Unix(1700000000, 0)
	d := feishuDispatch()
	exp := now.Add(time.Second).UnixMilli()
	binding := FeishuConfirmationBinding{
		AppID: "cli_test", TenantKey: "tenant-1", InitiatorOpenID: "ou_test", CardMessageID: "om_card",
		OriginalDispatch: d, Decision: "approve", BindingHash: model.ConfirmationHash(d.Payload, exp), ExpiresAt: exp,
	}
	r := feishuTestServer(t, &now, feishuResolverFunc(func(ctx context.Context, app, tenant, ref string) (FeishuConfirmationBinding, error) {
		if app != "cli_test" || tenant != "tenant-1" || ref != "opaque-button" {
			return FeishuConfirmationBinding{}, model.Forbidden
		}
		return binding, nil
	}))
	const card = `{"schema":"2.0","header":{"event_id":"card-1","event_type":"card.action.trigger","app_id":"cli_test","tenant_key":"tenant-1","token":"test-token","create_time":1700000000000},"event":{"operator":{"open_id":"ou_test","tenant_key":"tenant-1"},"context":{"open_message_id":"om_card"},"action":{"tag":"button","value":{"confirmation_ref":"opaque-button","decision":"deny","task_id":"attacker-task","expires_at":"1","target":{"executor_id":"outsider"}}}}}`
	verify := func(body, nonce string) (FeishuDelivery, error) {
		return r.app.VerifyFeishu("cli_test", feishuRequest(body, feishuTestStamp, nonce, ""))
	}
	out, err := verify(card, "card")
	if err != nil || out.Confirmation == nil || out.Confirmation.Decision != "approve" ||
		out.Confirmation.TaskID != jsonx.Str(d.Payload, "task_id") ||
		out.Confirmation.ContentHash != jsonx.Str(d.Payload, "content_hash") ||
		out.Confirmation.BindingHash != binding.BindingHash || out.Confirmation.ExpiresAt != exp ||
		!protocol.EqualJSON(out.Confirmation.Target, jsonx.Obj(d.Payload, "target")) {
		t.Fatalf("resolved card: %+v %v", out, err)
	}
	for i, pair := range [][2]string{
		{"ou_test", "ou_outsider"}, {"om_card", "om_other"}, {"opaque-button", "unregistered"},
		{`"operator":{"open_id":"ou_test","tenant_key":"tenant-1"}`, `"operator":{"open_id":"ou_test","tenant_key":"tenant-2"}`},
		{"test-token", "wrong"},
	} {
		if _, err := verify(strings.ReplaceAll(card, pair[0], pair[1]), fmt.Sprintf("reject-%d", i)); err != forbidden {
			t.Fatalf("card variant %d: %v", i, err)
		}
	}
	original := binding
	binding.BindingHash = strings.Repeat("0", 64)
	if _, err := verify(card, "bad-binding"); err != forbidden {
		t.Fatalf("bad binding hash: %v", err)
	}
	binding = original
	binding.ExpiresAt++
	if _, err := verify(card, "extended"); err != forbidden {
		t.Fatalf("changed binding expiry: %v", err)
	}
	binding = original
	changed := feishuDispatch()
	jsonx.Obj(changed.Payload, "target")["agent_id"] = "unregistered"
	changed.Payload["content_hash"] = model.DispatchHash(changed.Payload)
	binding.OriginalDispatch = changed
	binding.BindingHash = model.ConfirmationHash(changed.Payload, exp)
	if _, err := verify(card, "unregistered-target"); err != forbidden {
		t.Fatalf("unregistered target with internally valid hashes: %v", err)
	}
	binding = original
	changed = feishuDispatch()
	changed.Payload["instruction"] = "changed text with original content hash"
	binding.OriginalDispatch = changed
	if _, err := verify(card, "changed-content"); err != forbidden {
		t.Fatalf("changed original snapshot content: %v", err)
	}
	binding = original
	registered := r.opts.FeishuTargetRegistered
	r.opts.FeishuTargetRegistered = nil
	r.reopen()
	if _, err := verify(card, "missing-registry"); err != forbidden {
		t.Fatalf("missing target registry: %v", err)
	}
	r.opts.FeishuTargetRegistered = registered
	r.reopen()
	now = time.UnixMilli(exp)
	if _, err := verify(card, "expired"); err != expired {
		t.Fatalf("exclusive expiry: %v", err)
	}
}

func TestUnsupportedEnvelopeVersion(t *testing.T) {
	if _, err := model.DecodeEnvelope([]byte(`{"version":2}`)); err != model.UnsupportedVersion {
		t.Fatalf("version error = %v", err)
	}
}
