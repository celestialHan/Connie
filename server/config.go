package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"mime"
	"regexp"
	"slices"
	"strings"
	"time"
)

const maxArtifact = 32 << 20
const maxTaskBytes = 64 << 20

type Source struct {
	MessageRef           string
	Initiator            string
	AuthorizationRef     string
	Target               []any
	ContentHash          string
	ReplyRef             string
	ConfirmationRequired bool
	AllowCancel          bool
	ReplyOutcome         string
}

func (s Source) matches(p Object) bool {
	return str(obj(p, "source"), "message_ref") == s.MessageRef &&
		str(p, "initiator") == s.Initiator && str(p, "authorization_ref") == s.AuthorizationRef &&
		str(p, "content_hash") == s.ContentHash && same(projectionTarget(obj(p, "target")), s.Target)
}

type seed struct {
	Media, Hash string
	Bytes       []byte
}

type Config struct {
	collab    map[string]Object // bootstrap bearer digest to verified registration
	mock      bool
	fixture   string
	executors map[string]string // bearer to executor ID
	agents    map[string][]string
	sources   map[string]Source
	ttl       time.Duration
	media     map[string]bool
	seeds     map[string]seed
}

var bearerPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func bearer(v any) bool {
	s, ok := v.(string)
	return ok && bearerPattern.MatchString(s)
}
func mediaType(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	t, params, err := mime.ParseMediaType(s)
	return err == nil && strings.Count(t, "/") == 1 && len(params) == 0 && !strings.Contains(t, "*")
}

// ParseConfig validates the entire startup registry before any data is opened.
func ParseConfig(raw []byte) (Config, error) {
	v, err := decode(raw)
	required := map[string]rule{
		"mock": boolean, "fixture_bearer": bearer,
		"executors": array(func(v any) bool {
			return shape(v, map[string]rule{"executor_id": id, "bearer": bearer, "agent_ids": array(id)}, nil)
		}),
		"mock_sources": array(func(v any) bool {
			return shape(v, map[string]rule{
				"message_ref": id, "initiator": id, "authorization_ref": id, "target": target, "content_hash": hash, "reply_ref": id,
				"confirmation_required": boolean, "allow_cancel": boolean, "reply_outcome": enum("sent", "unknown"),
			}, nil)
		}),
		"artifact_media_types": array(mediaType),
	}
	optional := map[string]rule{
		"collab_credentials":       array(collabRegistration),
		"confirmation_ttl_seconds": integer(1, 1800),
		"input_seeds": array(func(v any) bool {
			return shape(v, map[string]rule{"artifact_id": id, "type": mediaType, "bytes_base64": func(v any) bool { _, ok := v.(string); return ok }}, nil)
		}),
	}
	if err != nil || !shape(v, required, optional) {
		return Config{}, fmt.Errorf("invalid server config")
	}
	o := v.(Object)
	c := Config{
		mock: o["mock"].(bool), fixture: str(o, "fixture_bearer"), ttl: 600 * time.Second,
		executors: map[string]string{}, agents: map[string][]string{}, sources: map[string]Source{},
		media: map[string]bool{}, seeds: map[string]seed{},
	}
	if has(o, "confirmation_ttl_seconds") {
		c.ttl = time.Duration(num(o, "confirmation_ttl_seconds")) * time.Second
	}
	for _, v := range list(o, "executors") {
		e := v.(Object)
		ex, token := str(e, "executor_id"), str(e, "bearer")
		if _, exists := c.agents[ex]; exists || token == c.fixture || c.executors[token] != "" {
			return Config{}, fmt.Errorf("duplicate executor or bearer")
		}
		agents := []string{}
		for _, a := range list(e, "agent_ids") {
			agent := a.(string)
			if slices.Contains(agents, agent) {
				return Config{}, fmt.Errorf("duplicate agent")
			}
			agents = append(agents, agent)
		}
		c.agents[ex] = agents
		c.executors[token] = ex
	}
	for _, v := range list(o, "mock_sources") {
		p := v.(Object)
		t := obj(p, "target")
		ref := str(p, "message_ref")
		if _, exists := c.sources[ref]; exists || !c.registered(str(t, "executor_id"), str(t, "agent_id")) {
			return Config{}, fmt.Errorf("duplicate source or unregistered source target")
		}
		c.sources[ref] = Source{
			MessageRef: ref, Initiator: str(p, "initiator"), AuthorizationRef: str(p, "authorization_ref"),
			Target: projectionTarget(t), ContentHash: str(p, "content_hash"), ReplyRef: str(p, "reply_ref"),
			ConfirmationRequired: p["confirmation_required"].(bool), AllowCancel: p["allow_cancel"].(bool), ReplyOutcome: str(p, "reply_outcome"),
		}
	}
	for _, v := range list(o, "artifact_media_types") {
		t := v.(string)
		c.media[t] = true
	}
	for _, v := range list(o, "input_seeds") {
		p := v.(Object)
		key, media, encoded := str(p, "artifact_id"), str(p, "type"), str(p, "bytes_base64")
		if _, exists := c.seeds[key]; exists || !c.media[media] || len(encoded) > base64.StdEncoding.EncodedLen(maxArtifact) {
			return Config{}, fmt.Errorf("duplicate seed, disallowed media or oversized seed")
		}
		data, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil || len(data) > maxArtifact || strings.ContainsAny(encoded, "\r\n") {
			return Config{}, fmt.Errorf("invalid seed bytes")
		}
		digest := sha256.Sum256(data)
		c.seeds[key] = seed{media, hex.EncodeToString(digest[:]), data}
	}
	c.collab = map[string]Object{}
	for _, entry := range list(o, "collab_credentials") {
		reg := entry.(Object)
		key := str(reg, "bearer_hash")
		if c.collab[key] != nil || key == collabDigest([]byte(c.fixture)) {
			return Config{}, fmt.Errorf("duplicate collaboration credential")
		}
		for secret := range c.executors {
			if key == collabDigest([]byte(secret)) {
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
