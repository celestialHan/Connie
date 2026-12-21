package serverapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"connie/internal/identity"
)

var ErrInvalidInput = errors.New("invalid collaboration input")

func ValidID(id string) bool { return identity.ValidID(id) }

func ValidReportKind(kind string) bool {
	return kind == "progress" || kind == "blocked" || kind == "result"
}

func MessagePayload(text, replyTo string) map[string]any {
	payload := map[string]any{"text": text}
	if replyTo != "" {
		payload["item_id"] = replyTo
	}
	return payload
}

func ReadInbox(path, ack, itemID, cursor string, more []string, send func(method, path string, payload any) (map[string]any, error)) (map[string]any, error) {
	if ack != "" {
		if !ValidID(ack) {
			return nil, ErrInvalidInput
		}
		body := map[string]any{"request_id": "inbox:" + ack}
		if len(more) > 0 {
			if len(more) >= 50 {
				return nil, ErrInvalidInput
			}
			for _, id := range more {
				if !ValidID(id) {
					return nil, ErrInvalidInput
				}
			}
			sum := sha256.Sum256([]byte(ack + ":" + strings.Join(more, ":")))
			body["request_id"] = "inbox-page:" + hex.EncodeToString(sum[:])
			body["additional_items"] = more
		}
		return send(http.MethodPost, path+"/"+ack+"/ack", body)
	}
	if itemID != "" {
		if !ValidID(itemID) || cursor != "" {
			return nil, ErrInvalidInput
		}
		return send(http.MethodGet, path+"/"+itemID, nil)
	}
	if cursor == "" {
		return send(http.MethodGet, path+"?view=unread", nil)
	}
	after, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil || after < 0 {
		return nil, ErrInvalidInput
	}
	return send(http.MethodGet, path+"?after="+strconv.FormatInt(after, 10), nil)
}

var secretText = regexp.MustCompile(`(?i)Bearer [A-Za-z0-9._~+/=-]+`)

func RequestResult(ctx context.Context, client *HTTP, method, path, token string, body any) (map[string]any, error) {
	raw, err := client.Request(ctx, method, path, token, body, 4*1024*1024)
	if err != nil {
		return nil, err
	}
	return DecodeResult(raw, token)
}

func DecodeResult(raw json.RawMessage, credential string) (map[string]any, error) {
	var out map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	scrub(out, credential)
	return out, nil
}

func scrub(value any, token string) any {
	switch v := value.(type) {
	case string:
		return secretText.ReplaceAllString(strings.ReplaceAll(v, token, "[redacted]"), "[redacted]")
	case []any:
		for i, item := range v {
			v[i] = scrub(item, token)
		}
	case map[string]any:
		for key, item := range v {
			switch key {
			case "token", "approval_ticket", "attach_proof", "lease":
				delete(v, key)
			default:
				v[key] = scrub(item, token)
			}
		}
	}
	return value
}
