package server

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
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const feishuWindow = 5 * time.Minute
const feishuCardAction = "card.action.trigger"

// FeishuApp is installed by the server owner. App ID is the key in Options.FeishuApps.
type FeishuApp struct {
	EncryptKey        string
	VerificationToken string
	TenantKey         string
	InitiatorOpenIDs  []string
}

// FeishuDelivery contains only the normalized fields used by the receiver.
// MessageContent is untrusted user input. A delivery does not authorize dispatch.
type FeishuDelivery struct {
	AppID, TenantKey, EventID, EventType   string
	ActorOpenID, MessageID, MessageContent string
	Challenge                              string
	Confirmation                           *FeishuConfirmation
}

// FeishuConfirmationBinding comes from a server-owned record created when the
// original card was issued. Each button has its own opaque reference.
type FeishuConfirmationBinding struct {
	AppID, TenantKey, InitiatorOpenID, CardMessageID string
	OriginalDispatch                                 Envelope
	Decision, BindingHash                            string
	ExpiresAt                                        int64 // Unix milliseconds
}

type FeishuConfirmationResolver interface {
	LookupFeishuConfirmation(ctx context.Context, appID, tenantKey, reference string) (FeishuConfirmationBinding, error)
}

type FeishuConfirmation struct {
	TaskID, ContentHash, BindingHash, Decision string
	ExpiresAt                                  int64
	Target                                     Object
}

func copyFeishuApps(input map[string]FeishuApp) (map[string]FeishuApp, error) {
	apps := make(map[string]FeishuApp, len(input))
	for appID, app := range input {
		if !id(appID) || !id(app.TenantKey) || !id(app.VerificationToken) || !id(app.EncryptKey) {
			return nil, fmt.Errorf("incomplete or invalid Feishu app configuration")
		}
		for _, initiator := range app.InitiatorOpenIDs {
			if !id(initiator) {
				return nil, fmt.Errorf("invalid Feishu initiator registration")
			}
		}
		app.InitiatorOpenIDs = slices.Clone(app.InitiatorOpenIDs)
		apps[appID] = app
	}
	return apps, nil
}

// VerifyFeishu reads a single delivery. The caller must select appID from
// trusted route configuration, never from request JSON. A successful signed
// delivery consumes its nonce durably. This method does not enqueue work or
// apply a confirmation. A business handler would still need its own atomic
// task/decision checks and event deduplication.
func (s *Server) VerifyFeishu(appID string, r *http.Request) (out FeishuDelivery, verifyErr error) {
	var link logLink
	defer func() {
		if verifyErr != nil {
			level, reason, status := logFailure(verifyErr)
			s.log(level, "feishu.rejected", link, "reason", reason, "http_status", status)
			if classified, ok := verifyErr.(classifiedFailure); ok {
				verifyErr = classified.error
			}
		} else {
			s.log(slog.LevelInfo, "feishu.accepted", link)
		}
	}()
	app, ok := s.feishuApps[appID]
	if !ok {
		return FeishuDelivery{}, notFound
	}
	if r.Method != http.MethodPost {
		return FeishuDelivery{}, wrongMethod
	}
	if !contentType(r, "application/json") || !identity(r) {
		return FeishuDelivery{}, unsupportedMedia
	}
	if r.ContentLength > maxEnvelope {
		return FeishuDelivery{}, tooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxEnvelope+1))
	if err != nil {
		return FeishuDelivery{}, invalid
	}
	if len(raw) > maxEnvelope {
		return FeishuDelivery{}, tooLarge
	}

	now := s.now()
	headers := r.Header
	if len(headers.Values("X-Lark-Request-Timestamp")) == 0 &&
		len(headers.Values("X-Lark-Request-Nonce")) == 0 && len(headers.Values("X-Lark-Signature")) == 0 {
		// The SDK allows token-authenticated URL challenges. Only a plaintext,
		// challenge-only object can use this path, and it cannot enter business processing.
		return feishuChallenge(appID, app, raw)
	}
	stamp, nonce, err := verifyFeishuSignature(app.EncryptKey, headers, raw, now)
	if err != nil {
		return FeishuDelivery{}, classifiedFailure{err, "signature_invalid"}
	}
	body, err := feishuBody(raw, app.EncryptKey)
	if err != nil {
		return FeishuDelivery{}, classifiedFailure{err, "body_invalid"}
	}
	var delivery FeishuDelivery
	if str(body, "type") == "url_verification" {
		delivery, err = parseFeishuChallenge(appID, app, body)
	} else {
		delivery, err = s.normalizeFeishu(r.Context(), appID, app, body, now)
	}
	if err != nil {
		return FeishuDelivery{}, err
	}
	link.message = delivery.MessageID
	if c := delivery.Confirmation; c != nil {
		link.task = c.TaskID
		link.target(c.Target)
	}
	ctx := context.WithValue(r.Context(), requestLogKey{}, &requestLog{link: link})
	if err := s.transact(ctx, func(tx *sql.Tx) error {
		// Recheck the window after resolver/transaction waits. Keep a nonce until
		// the final second in which its signed timestamp could still be accepted.
		current := s.now().Unix()
		if !freshFeishuTimestamp(stamp, current) {
			return classifiedFailure{forbidden, "signature_stale"}
		}
		if _, err := tx.Exec("DELETE FROM feishu_nonce WHERE expires_at < ?", current); err != nil {
			return err
		}
		result, err := tx.Exec(`INSERT INTO feishu_nonce(app_id,nonce,expires_at) VALUES(?,?,?)
ON CONFLICT(app_id,nonce) DO NOTHING`, appID, nonce, stamp+int64(feishuWindow/time.Second))
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return classifiedFailure{conflict, "nonce_replay"}
		}
		if delivery.Confirmation != nil && s.now().UnixMilli() >= delivery.Confirmation.ExpiresAt {
			return expired
		}
		return nil
	}); err != nil {
		return FeishuDelivery{}, err
	}
	return delivery, nil
}

func feishuHeader(h http.Header, name string) string {
	values := h.Values(name)
	if len(values) == 1 {
		return values[0]
	}
	return ""
}

func freshFeishuTimestamp(stamp, now int64) bool {
	window := int64(feishuWindow / time.Second)
	return stamp >= now-window && stamp <= now+window
}

// Feishu SDK event.Signature hashes the timestamp, nonce, EncryptKey and exact
// raw HTTP body, in that order. Header and freshness requirements are local policy.
func verifyFeishuSignature(key string, h http.Header, raw []byte, now time.Time) (int64, string, error) {
	rawStamp := feishuHeader(h, "X-Lark-Request-Timestamp")
	nonce := feishuHeader(h, "X-Lark-Request-Nonce")
	sig := feishuHeader(h, "X-Lark-Signature")
	stamp, err := strconv.ParseInt(rawStamp, 10, 64)
	if err != nil || stamp <= 0 || strconv.FormatInt(stamp, 10) != rawStamp ||
		!freshFeishuTimestamp(stamp, now.Unix()) || !id(nonce) ||
		strings.ContainsAny(nonce, ", \t\r\n") || !digest.MatchString(sig) {
		return 0, "", forbidden
	}
	hsh := sha256.New()
	io.WriteString(hsh, rawStamp)
	io.WriteString(hsh, nonce)
	io.WriteString(hsh, key)
	hsh.Write(raw)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(hsh.Sum(nil))), []byte(sig)) != 1 {
		return 0, "", forbidden
	}
	return stamp, nonce, nil
}

func feishuObject(raw []byte) (Object, error) {
	v, err := decodeJSON(raw, false)
	o, ok := v.(Object)
	if err != nil || !ok {
		return nil, invalid
	}
	return o, nil
}

func feishuBody(raw []byte, key string) (Object, error) {
	body, err := feishuObject(raw)
	if err != nil || !has(body, "encrypt") {
		return body, err
	}
	if len(body) != 1 {
		return nil, invalid
	}
	data, err := base64.StdEncoding.DecodeString(str(body, "encrypt"))
	if err != nil || len(data) < 2*aes.BlockSize || len(data)%aes.BlockSize != 0 {
		return nil, invalid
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
		return nil, invalid
	}
	return feishuObject(plain[first : last+1])
}

func feishuChallenge(appID string, app FeishuApp, raw []byte) (FeishuDelivery, error) {
	body, err := feishuObject(raw)
	if err != nil {
		return FeishuDelivery{}, err
	}
	return parseFeishuChallenge(appID, app, body)
}

func feishuToken(want, got string) bool {
	a, b := sha256.Sum256([]byte(want)), sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func parseFeishuChallenge(appID string, app FeishuApp, body Object) (FeishuDelivery, error) {
	challenge := str(body, "challenge")
	if len(body) != 3 || str(body, "type") != "url_verification" || !id(challenge) {
		return FeishuDelivery{}, forbidden
	}
	if !feishuToken(app.VerificationToken, str(body, "token")) {
		return FeishuDelivery{}, classifiedFailure{forbidden, "token_mismatch"}
	}
	return FeishuDelivery{AppID: appID, Challenge: challenge}, nil
}

func (s *Server) normalizeFeishu(ctx context.Context, appID string, app FeishuApp, body Object, now time.Time) (FeishuDelivery, error) {
	header, event := obj(body, "header"), obj(body, "event")
	eventID, eventType := str(header, "event_id"), str(header, "event_type")
	if str(body, "schema") != "2.0" || event == nil || !id(eventID) || !id(eventType) {
		return FeishuDelivery{}, invalid
	}
	if str(header, "app_id") != appID || str(header, "tenant_key") != app.TenantKey {
		return FeishuDelivery{}, forbidden
	}
	if !feishuToken(app.VerificationToken, str(header, "token")) {
		return FeishuDelivery{}, classifiedFailure{forbidden, "token_mismatch"}
	}
	out := FeishuDelivery{AppID: appID, TenantKey: app.TenantKey, EventID: eventID, EventType: eventType}
	switch eventType {
	case "im.message.receive_v1":
		sender, message := obj(event, "sender"), obj(event, "message")
		out.ActorOpenID = str(obj(sender, "sender_id"), "open_id")
		out.MessageID = str(message, "message_id")
		out.MessageContent = str(message, "content")
		if str(sender, "sender_type") != "user" || !id(out.ActorOpenID) || !id(out.MessageID) {
			return FeishuDelivery{}, forbidden
		}
		if tenant := str(sender, "tenant_key"); has(sender, "tenant_key") && tenant != app.TenantKey {
			return FeishuDelivery{}, forbidden
		}
	case feishuCardAction:
		operator := obj(event, "operator")
		out.ActorOpenID = str(operator, "open_id")
		out.MessageID = str(obj(event, "context"), "open_message_id")
		ref := str(obj(obj(event, "action"), "value"), "confirmation_ref")
		if !slices.Contains(app.InitiatorOpenIDs, out.ActorOpenID) || !id(out.MessageID) || !id(ref) || s.feishuConfirmations == nil ||
			str(operator, "tenant_key") != app.TenantKey {
			return FeishuDelivery{}, forbidden
		}
		binding, err := s.feishuConfirmations.LookupFeishuConfirmation(ctx, appID, app.TenantKey, ref)
		if err != nil {
			return FeishuDelivery{}, err
		}
		out.Confirmation, err = s.bindFeishuConfirmation(out, binding, now)
		if err != nil {
			return FeishuDelivery{}, err
		}
	}
	return out, nil
}

func (s *Server) bindFeishuConfirmation(delivery FeishuDelivery, b FeishuConfirmationBinding, now time.Time) (*FeishuConfirmation, error) {
	if b.AppID != delivery.AppID || b.TenantKey != delivery.TenantKey ||
		b.InitiatorOpenID != delivery.ActorOpenID || b.CardMessageID != delivery.MessageID ||
		(b.Decision != "approve" && b.Decision != "deny") || b.ExpiresAt < 1 || b.ExpiresAt > maxSafe {
		return nil, forbidden
	}
	raw, err := json.Marshal(b.OriginalDispatch)
	if err != nil || len(raw) > maxEnvelope {
		return nil, forbidden
	}
	e, err := decodeEnvelope(raw)
	if err != nil || e.Type != "dispatch" {
		return nil, forbidden
	}
	p := e.Payload
	target := obj(p, "target")
	if str(p, "initiator") != b.InitiatorOpenID || !s.config.registered(str(target, "executor_id"), str(target, "agent_id")) ||
		str(p, "content_hash") != dispatchHash(p) || b.BindingHash != confirmationHash(p, b.ExpiresAt) {
		return nil, forbidden
	}
	if now.UnixMilli() >= b.ExpiresAt {
		return nil, expired
	}
	return &FeishuConfirmation{TaskID: str(p, "task_id"), ContentHash: str(p, "content_hash"),
		BindingHash: b.BindingHash, Decision: b.Decision, ExpiresAt: b.ExpiresAt, Target: target}, nil
}
