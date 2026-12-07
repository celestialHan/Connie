package handler

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	"connie/internal/server/service"
)

type Config struct {
	wakeup    bool
	collab    map[string]Object // bootstrap bearer digest to verified registration
	mock      bool
	fixture   string
	executors map[string]string // bearer to executor ID
	agents    map[string][]string
	sources   map[string]model.Source
	ttl       time.Duration
	media     map[string]bool
	seeds     map[string]model.Seed
}

// ParseConfig validates the entire startup registry before any data is opened.
func ParseConfig(raw []byte) (Config, error) {
	v, err := wirejson.Decode(raw)
	required := map[string]wirejson.Rule{
		"mock": wirejson.Boolean, "fixture_bearer": httpx.ValidBearer,
		"executors": wirejson.Array(func(v any) bool {
			return wirejson.Shape(v, map[string]wirejson.Rule{"executor_id": wirejson.ID, "bearer": httpx.ValidBearer, "agent_ids": wirejson.Array(wirejson.ID)}, nil)
		}),
		"mock_sources": wirejson.Array(func(v any) bool {
			return wirejson.Shape(v, map[string]wirejson.Rule{
				"message_ref": wirejson.ID, "initiator": wirejson.ID, "authorization_ref": wirejson.ID, "target": model.ValidTarget, "content_hash": wirejson.Hash, "reply_ref": wirejson.ID,
				"confirmation_required": wirejson.Boolean, "allow_cancel": wirejson.Boolean, "reply_outcome": wirejson.Enum("sent", "unknown"),
			}, nil)
		}),
		"artifact_media_types": wirejson.Array(service.ValidMediaType),
	}
	optional := map[string]wirejson.Rule{
		"collab_ws_wakeup":         wirejson.Boolean,
		"collab_credentials":       wirejson.Array(service.Registration),
		"confirmation_ttl_seconds": wirejson.Integer(1, 1800),
		"input_seeds": wirejson.Array(func(v any) bool {
			return wirejson.Shape(v, map[string]wirejson.Rule{"artifact_id": wirejson.ID, "type": service.ValidMediaType, "bytes_base64": func(v any) bool { _, ok := v.(string); return ok }}, nil)
		}),
	}
	if err != nil || !wirejson.Shape(v, required, optional) {
		return Config{}, fmt.Errorf("invalid server config")
	}
	o := v.(Object)
	c := Config{
		wakeup: o["collab_ws_wakeup"] == true, mock: o["mock"].(bool), fixture: wirejson.Str(o, "fixture_bearer"), ttl: 600 * time.Second,
		executors: map[string]string{}, agents: map[string][]string{}, sources: map[string]model.Source{},
		media: map[string]bool{}, seeds: map[string]model.Seed{},
	}
	if wirejson.Has(o, "confirmation_ttl_seconds") {
		c.ttl = time.Duration(wirejson.Num(o, "confirmation_ttl_seconds")) * time.Second
	}
	for _, v := range wirejson.List(o, "executors") {
		e := v.(Object)
		ex, token := wirejson.Str(e, "executor_id"), wirejson.Str(e, "bearer")
		if _, exists := c.agents[ex]; exists || token == c.fixture || c.executors[token] != "" {
			return Config{}, fmt.Errorf("duplicate executor or bearer")
		}
		agents := []string{}
		for _, a := range wirejson.List(e, "agent_ids") {
			agent := a.(string)
			if slices.Contains(agents, agent) {
				return Config{}, fmt.Errorf("duplicate agent")
			}
			agents = append(agents, agent)
		}
		c.agents[ex] = agents
		c.executors[token] = ex
	}
	for _, v := range wirejson.List(o, "mock_sources") {
		p := v.(Object)
		t := wirejson.Obj(p, "target")
		ref := wirejson.Str(p, "message_ref")
		if _, exists := c.sources[ref]; exists || !c.registered(wirejson.Str(t, "executor_id"), wirejson.Str(t, "agent_id")) {
			return Config{}, fmt.Errorf("duplicate source or unregistered source target")
		}
		c.sources[ref] = model.Source{
			MessageRef: ref, Initiator: wirejson.Str(p, "initiator"), AuthorizationRef: wirejson.Str(p, "authorization_ref"),
			Target: model.ProjectionTarget(t), ContentHash: wirejson.Str(p, "content_hash"), ReplyRef: wirejson.Str(p, "reply_ref"),
			ConfirmationRequired: p["confirmation_required"].(bool), AllowCancel: p["allow_cancel"].(bool), ReplyOutcome: wirejson.Str(p, "reply_outcome"),
		}
	}
	for _, v := range wirejson.List(o, "artifact_media_types") {
		t := v.(string)
		c.media[t] = true
	}
	for _, v := range wirejson.List(o, "input_seeds") {
		p := v.(Object)
		key, media, encoded := wirejson.Str(p, "artifact_id"), wirejson.Str(p, "type"), wirejson.Str(p, "bytes_base64")
		if _, exists := c.seeds[key]; exists || !c.media[media] || len(encoded) > base64.StdEncoding.EncodedLen(model.MaxArtifact) {
			return Config{}, fmt.Errorf("duplicate seed, disallowed media or oversized seed")
		}
		data, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil || len(data) > model.MaxArtifact || strings.ContainsAny(encoded, "\r\n") {
			return Config{}, fmt.Errorf("invalid seed bytes")
		}
		digest := sha256.Sum256(data)
		c.seeds[key] = model.Seed{Media: media, Hash: hex.EncodeToString(digest[:]), Bytes: data}
	}
	c.collab = map[string]Object{}
	for _, entry := range wirejson.List(o, "collab_credentials") {
		reg := entry.(Object)
		key := wirejson.Str(reg, "bearer_hash")
		if c.collab[key] != nil || key == service.Digest([]byte(c.fixture)) {
			return Config{}, fmt.Errorf("duplicate collaboration credential")
		}
		for secret := range c.executors {
			if key == service.Digest([]byte(secret)) {
				return Config{}, fmt.Errorf("overlapping collaboration credential")
			}
		}
		delete(reg, "bearer_hash")
		c.collab[key] = reg
	}
	return c, nil
}

func (c Config) registered(executor, agent string) bool {
	return slices.Contains(c.agents[executor], agent)
}
