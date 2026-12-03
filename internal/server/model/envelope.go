package model

import (
	"strconv"

	"connie/internal/pkg/wirejson"
)

const MaxEnvelope = 1 << 20
const MaxSafe = wirejson.MaxSafe

type Envelope struct {
	Version   int    `json:"version"`
	Type      string `json:"type"`
	MessageID string `json:"message_id"`
	Payload   Object `json:"payload"`
}

func ValidTarget(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"executor_id": wirejson.ID, "agent_id": wirejson.ID, "mode": wirejson.Enum("bind_existing", "create_managed")}, map[string]wirejson.Rule{"threadId": wirejson.ID}) &&
		(wirejson.Str(v.(Object), "mode") == "bind_existing") == wirejson.Has(v.(Object), "threadId")
}
func source(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"message_ref": wirejson.ID}, nil)
}
func artifactInput(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"artifact_id": wirejson.ID, "hash": wirejson.Hash}, nil)
}
func constraints(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"workdir": wirejson.ID, "action_scope": wirejson.Array(wirejson.Text)}, nil)
}
func eventError(v any) bool {
	return wirejson.Shape(v, map[string]wirejson.Rule{"code": wirejson.Text, "message": wirejson.Text}, nil)
}

func DecodeEnvelope(b []byte) (Envelope, error) {
	v, err := wirejson.Decode(b)
	if err != nil {
		return Envelope{}, Invalid
	}
	o, ok := v.(Object)
	if !ok {
		return Envelope{}, Invalid
	}
	if wirejson.Integer(0, MaxSafe)(o["version"]) && wirejson.Num(o, "version") != 1 {
		return Envelope{}, UnsupportedVersion
	}
	if !wirejson.Shape(o, map[string]wirejson.Rule{"version": wirejson.Integer(1, 1), "message_id": wirejson.ID, "type": wirejson.Text, "payload": func(v any) bool { _, ok := v.(Object); return ok }}, nil) {
		return Envelope{}, Invalid
	}
	e := Envelope{1, wirejson.Str(o, "type"), wirejson.Str(o, "message_id"), wirejson.Obj(o, "payload")}
	if !validPayload(e.Type, e.Payload) {
		return Envelope{}, Invalid
	}
	return e, nil
}

func validPayload(kind string, p Object) bool {
	req := map[string]wirejson.Rule{"task_id": wirejson.ID, "idempotency_key": wirejson.ID, "content_hash": wirejson.Hash}
	opt := map[string]wirejson.Rule{}
	switch kind {
	case "dispatch", "confirmation":
		req["source"], req["initiator"], req["authorization_ref"], req["target"] = source, wirejson.ID, wirejson.ID, ValidTarget
		if kind == "dispatch" {
			req["instruction"], req["input_artifacts"], req["constraints"] = wirejson.Text, wirejson.Array(artifactInput), constraints
		} else {
			req["decision"], req["expires_at"], req["binding_hash"] = wirejson.Enum("approve", "deny"), wirejson.Integer(1, MaxSafe), wirejson.Hash
		}
	case "cancel_request":
		req["target"], req["reason"] = ValidTarget, wirejson.Text
	case "artifact_manifest":
		req["artifact_id"], req["hash"], req["size"], req["type"], req["local_ref"] = wirejson.ID, wirejson.Hash, wirejson.Integer(0, MaxSafe), wirejson.Text, wirejson.ID
	case "status", "result", "sync":
		req["event_seq"], req["execution_state"] = wirejson.Integer(1, MaxSafe), wirejson.Enum("accepted", "running", "unknown", "succeeded", "failed", "cancelled")
		opt["threadId"], opt["turnId"] = wirejson.ID, wirejson.ID
		if kind == "sync" {
			req["last_event_seq"], opt["result_ref"] = wirejson.Integer(0, MaxSafe), wirejson.ID
		} else {
			opt["evidence"], opt["error"] = wirejson.Enum("turn_started", "completed", "failed", "interrupted", "start_revoked"), eventError
		}
		if kind == "result" {
			req["execution_state"] = wirejson.Enum("succeeded", "failed", "cancelled")
			req["summary"], req["artifact_ids"] = func(v any) bool { _, ok := v.(string); return ok }, wirejson.Array(wirejson.ID)
		}
	default:
		return false
	}
	if !wirejson.Shape(p, req, opt) || (wirejson.Has(p, "turnId") && !wirejson.Has(p, "threadId")) {
		return false
	}
	state, evidence, turn := wirejson.Str(p, "execution_state"), wirejson.Str(p, "evidence"), wirejson.Has(p, "turnId")
	if kind == "sync" {
		switch state {
		case "accepted":
			return !turn && !wirejson.Has(p, "result_ref")
		case "running":
			return turn && !wirejson.Has(p, "result_ref")
		case "unknown":
			return !wirejson.Has(p, "result_ref")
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
		return turn && evidence == "failed" && wirejson.Has(p, "error")
	case "cancelled":
		return (turn && evidence == "interrupted") || (!turn && evidence == "start_revoked")
	}
	return true
}

func ProjectionTarget(t Object) []any {
	a := []any{t["executor_id"], t["agent_id"], t["mode"]}
	if wirejson.Has(t, "threadId") {
		a = append(a, t["threadId"])
	}
	return a
}

func DispatchHash(p Object) string {
	inputs := []any{}
	for _, input := range wirejson.List(p, "input_artifacts") {
		a := input.(Object)
		inputs = append(inputs, []any{a["artifact_id"], a["hash"]})
	}
	c := wirejson.Obj(p, "constraints")
	return wirejson.CanonicalHash([]any{"connie:f1:task", ProjectionTarget(wirejson.Obj(p, "target")), p["instruction"], inputs, []any{c["workdir"], c["action_scope"]}})
}
func ConfirmationHash(p Object, expires int64) string {
	return wirejson.CanonicalHash([]any{"connie:f1:confirmation", p["task_id"], p["content_hash"], ProjectionTarget(wirejson.Obj(p, "target")), strconv.FormatInt(expires, 10)})
}

type Object = wirejson.Object

func (e *Envelope) UnmarshalJSON(raw []byte) error {
	d, err := DecodeEnvelope(raw)
	if err == nil {
		*e = d
	}
	return err
}
