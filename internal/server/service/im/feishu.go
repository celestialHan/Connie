package im

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

const Window = 5 * time.Minute
const feishuCardAction = "card.action.trigger"

type Signature struct{ Timestamp, Nonce, Digest []string }

type Service struct {
	Apps          map[string]model.FeishuApp
	Confirmations model.FeishuConfirmationResolver
	Registered    func(executor, agent string) bool
	Now           func() time.Time
	Transact      func(ctx context.Context, fn func(tx *sql.Tx) error) error
}

func (s Service) App(id string) (model.FeishuApp, bool) {
	app, ok := s.Apps[id]
	return app, ok
}
func CopyApps(input map[string]model.FeishuApp) (map[string]model.FeishuApp, error) {
	apps := make(map[string]model.FeishuApp, len(input))
	for appID, app := range input {
		if !wirejson.ID(appID) || !wirejson.ID(app.TenantKey) || !wirejson.ID(app.VerificationToken) || !wirejson.ID(app.EncryptKey) {
			return nil, fmt.Errorf("incomplete or invalid Feishu app configuration")
		}
		for _, initiator := range app.InitiatorOpenIDs {
			if !wirejson.ID(initiator) {
				return nil, fmt.Errorf("invalid Feishu initiator registration")
			}
		}
		app.InitiatorOpenIDs = slices.Clone(app.InitiatorOpenIDs)
		apps[appID] = app
	}
	return apps, nil
}

func (s Service) Verify(ctx context.Context, appID string, app model.FeishuApp, headers Signature, raw []byte, trace func(delivery model.FeishuDelivery) context.Context) (model.FeishuDelivery, error) {
	now := s.Now()
	if len(headers.Timestamp) == 0 &&
		len(headers.Nonce) == 0 && len(headers.Digest) == 0 {
		// The SDK allows token-authenticated URL challenges. Only a plaintext,
		// challenge-only object can use this path, and it cannot enter business processing.
		return feishuChallenge(appID, app, raw)
	}
	stamp, nonce, err := verifyFeishuSignature(app.EncryptKey, headers, raw, now)
	if err != nil {
		return model.FeishuDelivery{}, model.ClassifiedFailure{Err: err, Reason: "signature_invalid"}
	}
	body, err := feishuBody(raw, app.EncryptKey)
	if err != nil {
		return model.FeishuDelivery{}, model.ClassifiedFailure{Err: err, Reason: "body_invalid"}
	}
	var delivery model.FeishuDelivery
	if wirejson.Str(body, "type") == "url_verification" {
		delivery, err = parseFeishuChallenge(appID, app, body)
	} else {
		delivery, err = s.normalizeFeishu(ctx, appID, app, body, now)
	}
	if err != nil {
		return model.FeishuDelivery{}, err
	}
	ctx = trace(delivery)
	if err := s.Transact(ctx, func(tx *sql.Tx) error {
		// Recheck the window after resolver/transaction waits. Keep a nonce until
		// the final second in which its signed timestamp could still be accepted.
		current := s.Now().Unix()
		if !freshFeishuTimestamp(stamp, current) {
			return model.ClassifiedFailure{Err: model.Forbidden, Reason: "signature_stale"}
		}
		inserted, err := dal.ConsumeFeishuNonce(tx, appID, nonce, stamp+int64(Window/time.Second), current)
		if err != nil {
			return err
		}
		if !inserted {
			return model.ClassifiedFailure{Err: model.Conflict, Reason: "nonce_replay"}
		}
		if delivery.Confirmation != nil && s.Now().UnixMilli() >= delivery.Confirmation.ExpiresAt {
			return model.Expired
		}
		return nil
	}); err != nil {
		return model.FeishuDelivery{}, err
	}
	return delivery, nil
}

func feishuHeader(values []string) string {
	if len(values) == 1 {
		return values[0]
	}
	return ""
}

func freshFeishuTimestamp(stamp, now int64) bool {
	window := int64(Window / time.Second)
	return stamp >= now-window && stamp <= now+window
}

// Feishu SDK event.Signature hashes the timestamp, nonce, EncryptKey and exact
// raw HTTP body, in that order. Header and freshness requirements are local policy.
func verifyFeishuSignature(key string, h Signature, raw []byte, now time.Time) (int64, string, error) {
	rawStamp := feishuHeader(h.Timestamp)
	nonce := feishuHeader(h.Nonce)
	sig := feishuHeader(h.Digest)
	stamp, err := strconv.ParseInt(rawStamp, 10, 64)
	if err != nil || stamp <= 0 || strconv.FormatInt(stamp, 10) != rawStamp ||
		!freshFeishuTimestamp(stamp, now.Unix()) || !wirejson.ID(nonce) ||
		strings.ContainsAny(nonce, ", \t\r\n") || !wirejson.Hash(sig) {
		return 0, "", model.Forbidden
	}
	hsh := sha256.New()
	io.WriteString(hsh, rawStamp)
	io.WriteString(hsh, nonce)
	io.WriteString(hsh, key)
	hsh.Write(raw)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(hsh.Sum(nil))), []byte(sig)) != 1 {
		return 0, "", model.Forbidden
	}
	return stamp, nonce, nil
}

func feishuObject(raw []byte) (model.Object, error) {
	v, err := wirejson.DecodeJSON(raw, false)
	o, ok := v.(model.Object)
	if err != nil || !ok {
		return nil, model.Invalid
	}
	return o, nil
}

func feishuBody(raw []byte, key string) (model.Object, error) {
	body, err := feishuObject(raw)
	if err != nil || !wirejson.Has(body, "encrypt") {
		return body, err
	}
	if len(body) != 1 {
		return nil, model.Invalid
	}
	data, err := base64.StdEncoding.DecodeString(wirejson.Str(body, "encrypt"))
	if err != nil || len(data) < 2*aes.BlockSize || len(data)%aes.BlockSize != 0 {
		return nil, model.Invalid
	}
	digest := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(digest[:])
	if err != nil {
		return nil, err
	}
	iv, plain := data[:aes.BlockSize], data[aes.BlockSize:]
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, plain)
	// SDK EventDecrypt extracts the JSON between the first '{' and last '}'.
	first, last := bytes.IndexByte(plain, '{'), bytes.LastIndexByte(plain, '}')
	if first < 0 || last <= first {
		return nil, model.Invalid
	}
	return feishuObject(plain[first : last+1])
}

func feishuChallenge(appID string, app model.FeishuApp, raw []byte) (model.FeishuDelivery, error) {
	body, err := feishuObject(raw)
	if err != nil {
		return model.FeishuDelivery{}, err
	}
	return parseFeishuChallenge(appID, app, body)
}

func feishuToken(want, got string) bool {
	a, b := sha256.Sum256([]byte(want)), sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func parseFeishuChallenge(appID string, app model.FeishuApp, body model.Object) (model.FeishuDelivery, error) {
	challenge := wirejson.Str(body, "challenge")
	if len(body) != 3 || wirejson.Str(body, "type") != "url_verification" || !wirejson.ID(challenge) {
		return model.FeishuDelivery{}, model.Forbidden
	}
	if !feishuToken(app.VerificationToken, wirejson.Str(body, "token")) {
		return model.FeishuDelivery{}, model.ClassifiedFailure{Err: model.Forbidden, Reason: "token_mismatch"}
	}
	return model.FeishuDelivery{AppID: appID, Challenge: challenge}, nil
}

func (s Service) normalizeFeishu(ctx context.Context, appID string, app model.FeishuApp, body model.Object, now time.Time) (model.FeishuDelivery, error) {
	header, event := wirejson.Obj(body, "header"), wirejson.Obj(body, "event")
	eventID, eventType := wirejson.Str(header, "event_id"), wirejson.Str(header, "event_type")
	if wirejson.Str(body, "schema") != "2.0" || event == nil || !wirejson.ID(eventID) || !wirejson.ID(eventType) {
		return model.FeishuDelivery{}, model.Invalid
	}
	if wirejson.Str(header, "app_id") != appID || wirejson.Str(header, "tenant_key") != app.TenantKey {
		return model.FeishuDelivery{}, model.Forbidden
	}
	if !feishuToken(app.VerificationToken, wirejson.Str(header, "token")) {
		return model.FeishuDelivery{}, model.ClassifiedFailure{Err: model.Forbidden, Reason: "token_mismatch"}
	}
	out := model.FeishuDelivery{AppID: appID, TenantKey: app.TenantKey, EventID: eventID, EventType: eventType}
	switch eventType {
	case "im.message.receive_v1":
		sender, message := wirejson.Obj(event, "sender"), wirejson.Obj(event, "message")
		out.ActorOpenID = wirejson.Str(wirejson.Obj(sender, "sender_id"), "open_id")
		out.MessageID = wirejson.Str(message, "message_id")
		out.MessageContent = wirejson.Str(message, "content")
		if wirejson.Str(sender, "sender_type") != "user" || !wirejson.ID(out.ActorOpenID) || !wirejson.ID(out.MessageID) {
			return model.FeishuDelivery{}, model.Forbidden
		}
		if tenant := wirejson.Str(sender, "tenant_key"); wirejson.Has(sender, "tenant_key") && tenant != app.TenantKey {
			return model.FeishuDelivery{}, model.Forbidden
		}
	case feishuCardAction:
		operator := wirejson.Obj(event, "operator")
		out.ActorOpenID = wirejson.Str(operator, "open_id")
		out.MessageID = wirejson.Str(wirejson.Obj(event, "context"), "open_message_id")
		ref := wirejson.Str(wirejson.Obj(wirejson.Obj(event, "action"), "value"), "confirmation_ref")
		if !slices.Contains(app.InitiatorOpenIDs, out.ActorOpenID) || !wirejson.ID(out.MessageID) || !wirejson.ID(ref) || s.Confirmations == nil ||
			wirejson.Str(operator, "tenant_key") != app.TenantKey {
			return model.FeishuDelivery{}, model.Forbidden
		}
		binding, err := s.Confirmations.LookupFeishuConfirmation(ctx, appID, app.TenantKey, ref)
		if err != nil {
			return model.FeishuDelivery{}, err
		}
		out.Confirmation, err = s.bindFeishuConfirmation(out, binding, now)
		if err != nil {
			return model.FeishuDelivery{}, err
		}
	}
	return out, nil
}

func (s Service) bindFeishuConfirmation(delivery model.FeishuDelivery, b model.FeishuConfirmationBinding, now time.Time) (*model.FeishuConfirmation, error) {
	if b.AppID != delivery.AppID || b.TenantKey != delivery.TenantKey ||
		b.InitiatorOpenID != delivery.ActorOpenID || b.CardMessageID != delivery.MessageID ||
		(b.Decision != "approve" && b.Decision != "deny") || b.ExpiresAt < 1 || b.ExpiresAt > model.MaxSafe {
		return nil, model.Forbidden
	}
	raw, err := json.Marshal(b.OriginalDispatch)
	if err != nil || len(raw) > model.MaxEnvelope {
		return nil, model.Forbidden
	}
	e, err := model.DecodeEnvelope(raw)
	if err != nil || e.Type != "dispatch" {
		return nil, model.Forbidden
	}
	p := e.Payload
	target := wirejson.Obj(p, "target")
	if wirejson.Str(p, "initiator") != b.InitiatorOpenID || !s.Registered(wirejson.Str(target, "executor_id"), wirejson.Str(target, "agent_id")) ||
		wirejson.Str(p, "content_hash") != model.DispatchHash(p) || b.BindingHash != model.ConfirmationHash(p, b.ExpiresAt) {
		return nil, model.Forbidden
	}
	if now.UnixMilli() >= b.ExpiresAt {
		return nil, model.Expired
	}
	return &model.FeishuConfirmation{TaskID: wirejson.Str(p, "task_id"), ContentHash: wirejson.Str(p, "content_hash"),
		BindingHash: b.BindingHash, Decision: b.Decision, ExpiresAt: b.ExpiresAt, Target: target}, nil
}
