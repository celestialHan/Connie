package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
)

const MaxEnvelope = 1 << 20

type Envelope struct {
	Version   int    `json:"version"`
	Type      string `json:"type"`
	MessageID string `json:"message_id"`
	Payload   Object `json:"payload"`
}

func validTarget(v any) bool {
	return jsonx.Shape(v, map[string]jsonx.Rule{"executor_id": protocol.ValidID, "agent_id": protocol.ValidID, "mode": jsonx.Enum("bind_existing", "create_managed")}, map[string]jsonx.Rule{"threadId": protocol.ValidID}) &&
		(jsonx.Str(v.(Object), "mode") == "bind_existing") == jsonx.Has(v.(Object), "threadId")
}
func source(v any) bool {
	return jsonx.Shape(v, map[string]jsonx.Rule{"message_ref": protocol.ValidID}, nil)
}
func artifactInput(v any) bool {
	return jsonx.Shape(v, map[string]jsonx.Rule{"artifact_id": protocol.ValidID, "hash": protocol.ValidHash}, nil)
}
func constraints(v any) bool {
	return jsonx.Shape(v, map[string]jsonx.Rule{"workdir": protocol.ValidID, "action_scope": jsonx.Array(jsonx.Text)}, nil)
}

// DecodeEnvelope validates the original dispatch bound to a Feishu confirmation.
func DecodeEnvelope(b []byte) (Envelope, error) {
	v, err := protocol.DecodeJSON(b)
	if err != nil {
		return Envelope{}, Invalid
	}
	o, ok := v.(Object)
	if !ok {
		return Envelope{}, Invalid
	}
	if jsonx.Integer(0, protocol.MaxSafeInteger)(o["version"]) && jsonx.Num(o, "version") != 1 {
		return Envelope{}, UnsupportedVersion
	}
	if !jsonx.Shape(o, map[string]jsonx.Rule{"version": jsonx.Integer(1, 1), "message_id": protocol.ValidID, "type": jsonx.Enum("dispatch"), "payload": func(v any) bool { _, ok := v.(Object); return ok }}, nil) {
		return Envelope{}, Invalid
	}
	e := Envelope{1, jsonx.Str(o, "type"), jsonx.Str(o, "message_id"), jsonx.Obj(o, "payload")}
	if !validDispatch(e.Payload) {
		return Envelope{}, Invalid
	}
	return e, nil
}

func validDispatch(p Object) bool {
	return jsonx.Shape(p, map[string]jsonx.Rule{
		"task_id": protocol.ValidID, "idempotency_key": protocol.ValidID, "content_hash": protocol.ValidHash,
		"source": source, "initiator": protocol.ValidID, "authorization_ref": protocol.ValidID, "target": validTarget,
		"instruction": jsonx.Text, "input_artifacts": jsonx.Array(artifactInput), "constraints": constraints,
	}, nil)
}

func projectionTarget(t Object) []any {
	a := []any{t["executor_id"], t["agent_id"], t["mode"]}
	if jsonx.Has(t, "threadId") {
		a = append(a, t["threadId"])
	}
	return a
}

func DispatchHash(p Object) string {
	inputs := []any{}
	for _, input := range jsonx.List(p, "input_artifacts") {
		a := input.(Object)
		inputs = append(inputs, []any{a["artifact_id"], a["hash"]})
	}
	c := jsonx.Obj(p, "constraints")
	return canonicalHash([]any{"connie:f1:task", projectionTarget(jsonx.Obj(p, "target")), p["instruction"], inputs, []any{c["workdir"], c["action_scope"]}})
}
func ConfirmationHash(p Object, expires int64) string {
	return canonicalHash([]any{"connie:f1:confirmation", p["task_id"], p["content_hash"], projectionTarget(jsonx.Obj(p, "target")), strconv.FormatInt(expires, 10)})
}

type Object = jsonx.Object

// F1 hashes a length-prefixed projection, independent of the JSON encoding.
func writeCanonical(w io.Writer, v any) {
	switch x := v.(type) {
	case string:
		fmt.Fprintf(w, "s%d:%s", len(x), x)
	case []any:
		fmt.Fprintf(w, "a%d:", len(x))
		for _, item := range x {
			writeCanonical(w, item)
		}
	default:
		panic("invalid canonical projection")
	}
}

func canonicalHash(v []any) string {
	h := sha256.New()
	writeCanonical(h, v)
	return hex.EncodeToString(h.Sum(nil))
}
