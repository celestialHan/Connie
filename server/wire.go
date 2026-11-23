package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxEnvelope = 1 << 20
const maxSafe = 9007199254740991

type Object map[string]any

type Envelope struct {
	Version   int    `json:"version"`
	Type      string `json:"type"`
	MessageID string `json:"message_id"`
	Payload   Object `json:"payload"`
}

func str(o Object, k string) string { s, _ := o[k].(string); return s }
func obj(o Object, k string) Object { v, _ := o[k].(Object); return v }
func num(o Object, k string) int64  { n, _ := o[k].(json.Number).Int64(); return n }
func list(o Object, k string) []any { v, _ := o[k].([]any); return v }
func has(o Object, k string) bool   { _, ok := o[k]; return ok }

var errJSON = errors.New("invalid JSON")
var unsigned = regexp.MustCompile("^(0|[1-9][0-9]*)$")
var digest = regexp.MustCompile("^[0-9a-f]{64}$")

// encoding/json replaces unpaired surrogates. Check string escapes before
// tokenization, while preserving valid pairs and literal replacement characters.
func validScalars(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	inString := false
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			inString = !inString
		case inString && b[i] == '\\':
			i++
			if i >= len(b) {
				return false
			}
			if b[i] != 'u' {
				continue
			}
			code := func(start int) uint64 {
				if start+4 > len(b) {
					return 0
				}
				n, _ := strconv.ParseUint(string(b[start:start+4]), 16, 16)
				return n
			}
			n := code(i + 1)
			i += 4
			if n >= 0xdc00 && n <= 0xdfff {
				return false
			}
			if n >= 0xd800 && n <= 0xdbff {
				if i+6 >= len(b) || b[i+1] != '\\' || b[i+2] != 'u' {
					return false
				}
				m := code(i + 3)
				if m < 0xdc00 || m > 0xdfff {
					return false
				}
				i += 6
			}
		}
	}
	return true
}

func decode(b []byte) (any, error) {
	return decodeJSON(b, true)
}

func decodeJSON(b []byte, canonicalNumbers bool) (any, error) {
	if !validScalars(b) {
		return nil, errJSON
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := tokenValue(d, 0, canonicalNumbers)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errJSON
	}
	return v, nil
}

func tokenValue(d *json.Decoder, depth int, canonicalNumbers bool) (any, error) {
	if depth > 16 {
		return nil, errJSON
	}
	t, err := d.Token()
	if err != nil {
		return nil, errJSON
	}
	switch t {
	case json.Delim('{'):
		o := Object{}
		for d.More() {
			key, err := d.Token()
			k, ok := key.(string)
			if err != nil || !ok || has(o, k) {
				return nil, errJSON
			}
			v, err := tokenValue(d, depth+1, canonicalNumbers)
			if err != nil {
				return nil, err
			}
			o[k] = v
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errJSON
		}
		return o, nil
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, err := tokenValue(d, depth+1, canonicalNumbers)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errJSON
		}
		return a, nil
	}
	if n, ok := t.(json.Number); ok && canonicalNumbers {
		i, err := n.Int64()
		if err != nil || i > maxSafe || !unsigned.MatchString(string(n)) {
			return nil, errJSON
		}
	}
	return t, nil
}

type rule func(any) bool

func shape(v any, required, optional map[string]rule) bool {
	o, ok := v.(Object)
	if !ok {
		return false
	}
	for k := range required {
		if !has(o, k) {
			return false
		}
	}
	for k, value := range o {
		r := required[k]
		if r == nil {
			r = optional[k]
		}
		if r == nil || !r(value) {
			return false
		}
	}
	return true
}
func text(v any) bool { s, ok := v.(string); return ok && s != "" }
func id(v any) bool {
	s, ok := v.(string)
	return ok && len(s) > 0 && len(s) <= 1024 && utf8.ValidString(s)
}
func hash(v any) bool    { s, ok := v.(string); return ok && digest.MatchString(s) }
func boolean(v any) bool { _, ok := v.(bool); return ok }
func enum(options ...string) rule {
	return func(v any) bool {
		for _, s := range options {
			if s == v {
				return true
			}
		}
		return false
	}
}
func integer(min, max int64) rule {
	return func(v any) bool {
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		i, err := n.Int64()
		return err == nil && i >= min && i <= max
	}
}
func array(item rule) rule {
	return func(v any) bool {
		a, ok := v.([]any)
		if !ok {
			return false
		}
		for _, x := range a {
			if !item(x) {
				return false
			}
		}
		return true
	}
}
func target(v any) bool {
	return shape(v, map[string]rule{"executor_id": id, "agent_id": id, "mode": enum("bind_existing", "create_managed")}, map[string]rule{"threadId": id}) &&
		(str(v.(Object), "mode") == "bind_existing") == has(v.(Object), "threadId")
}
func source(v any) bool { return shape(v, map[string]rule{"message_ref": id}, nil) }
func artifactInput(v any) bool {
	return shape(v, map[string]rule{"artifact_id": id, "hash": hash}, nil)
}
func constraints(v any) bool {
	return shape(v, map[string]rule{"workdir": id, "action_scope": array(text)}, nil)
}
func eventError(v any) bool { return shape(v, map[string]rule{"code": text, "message": text}, nil) }

func decodeEnvelope(b []byte) (Envelope, error) {
	v, err := decode(b)
	if err != nil {
		return Envelope{}, invalid
	}
	o, ok := v.(Object)
	if !ok {
		return Envelope{}, invalid
	}
	if integer(0, maxSafe)(o["version"]) && num(o, "version") != 1 {
		return Envelope{}, unsupportedVersion
	}
	if !shape(o, map[string]rule{"version": integer(1, 1), "message_id": id, "type": text, "payload": func(v any) bool { _, ok := v.(Object); return ok }}, nil) {
		return Envelope{}, invalid
	}
	e := Envelope{1, str(o, "type"), str(o, "message_id"), obj(o, "payload")}
	if !validPayload(e.Type, e.Payload) {
		return Envelope{}, invalid
	}
	return e, nil
}

func validPayload(kind string, p Object) bool {
	req := map[string]rule{"task_id": id, "idempotency_key": id, "content_hash": hash}
	opt := map[string]rule{}
	switch kind {
	case "dispatch", "confirmation":
		req["source"], req["initiator"], req["authorization_ref"], req["target"] = source, id, id, target
		if kind == "dispatch" {
			req["instruction"], req["input_artifacts"], req["constraints"] = text, array(artifactInput), constraints
		} else {
			req["decision"], req["expires_at"], req["binding_hash"] = enum("approve", "deny"), integer(1, maxSafe), hash
		}
	case "cancel_request":
		req["target"], req["reason"] = target, text
	case "artifact_manifest":
		req["artifact_id"], req["hash"], req["size"], req["type"], req["local_ref"] = id, hash, integer(0, maxSafe), text, id
	case "status", "result", "sync":
		req["event_seq"], req["execution_state"] = integer(1, maxSafe), enum("accepted", "running", "unknown", "succeeded", "failed", "cancelled")
		opt["threadId"], opt["turnId"] = id, id
		if kind == "sync" {
			req["last_event_seq"], opt["result_ref"] = integer(0, maxSafe), id
		} else {
			opt["evidence"], opt["error"] = enum("turn_started", "completed", "failed", "interrupted", "start_revoked"), eventError
		}
		if kind == "result" {
			req["execution_state"] = enum("succeeded", "failed", "cancelled")
			req["summary"], req["artifact_ids"] = func(v any) bool { _, ok := v.(string); return ok }, array(id)
		}
	default:
		return false
	}
	if !shape(p, req, opt) || (has(p, "turnId") && !has(p, "threadId")) {
		return false
	}
	state, evidence, turn := str(p, "execution_state"), str(p, "evidence"), has(p, "turnId")
	if kind == "sync" {
		switch state {
		case "accepted":
			return !turn && !has(p, "result_ref")
		case "running":
			return turn && !has(p, "result_ref")
		case "unknown":
			return !has(p, "result_ref")
		case "succeeded", "failed":
			return turn
		}
		return true
	}
	switch state {
	case "accepted":
		return !turn && evidence == ""
	case "running":
		return turn && evidence == "turn_started"
	case "unknown":
		return evidence == ""
	case "succeeded":
		return turn && evidence == "completed"
	case "failed":
		return turn && evidence == "failed" && has(p, "error")
	case "cancelled":
		return (turn && evidence == "interrupted") || (!turn && evidence == "start_revoked")
	}
	return true
}

func projectionTarget(t Object) []any {
	a := []any{t["executor_id"], t["agent_id"], t["mode"]}
	if has(t, "threadId") {
		a = append(a, t["threadId"])
	}
	return a
}

func canonical(w io.Writer, v any) {
	switch x := v.(type) {
	case string:
		fmt.Fprintf(w, "s%d:%s", len(x), x)
	case []any:
		fmt.Fprintf(w, "a%d:", len(x))
		for _, item := range x {
			canonical(w, item)
		}
	default:
		panic("invalid canonical projection")
	}
}
func canonicalHash(v []any) string {
	h := sha256.New()
	canonical(h, v)
	return hex.EncodeToString(h.Sum(nil))
}
func dispatchHash(p Object) string {
	inputs := []any{}
	for _, input := range list(p, "input_artifacts") {
		a := input.(Object)
		inputs = append(inputs, []any{a["artifact_id"], a["hash"]})
	}
	c := obj(p, "constraints")
	return canonicalHash([]any{"connie:f1:task", projectionTarget(obj(p, "target")), p["instruction"], inputs, []any{c["workdir"], c["action_scope"]}})
}
func confirmationHash(p Object, expires int64) string {
	return canonicalHash([]any{"connie:f1:confirmation", p["task_id"], p["content_hash"], projectionTarget(obj(p, "target")), strconv.FormatInt(expires, 10)})
}

func jsonBytes(v any) []byte {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	raw := strings.TrimSuffix(b.String(), "\n")
	if !strings.Contains(raw, `\u202`) {
		return []byte(raw)
	}
	// JSON permits literal line separators. Remove encoding/json's extra
	// escaping so a valid envelope near the wire limit does not grow.
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			switch {
			case strings.HasPrefix(raw[i:], `\u2028`):
				out = utf8.AppendRune(out, '\u2028')
				i += 5
				continue
			case strings.HasPrefix(raw[i:], `\u2029`):
				out = utf8.AppendRune(out, '\u2029')
				i += 5
				continue
			default:
				out = append(out, raw[i])
				i++
			}
		}
		out = append(out, raw[i])
	}
	return out
}
func same(a, b any) bool { return bytes.Equal(jsonBytes(a), jsonBytes(b)) }
