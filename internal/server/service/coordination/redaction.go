package coordination

import (
	"context"
	"slices"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

// Redact only the outgoing user projection. Stored events and role responses
// retain their original content, and binding hashes and identifiers are untouched.
func (c *request) redactUserResponse(ctx context.Context, result model.Object) error {
	return c.redactText(ctx, result, c.Tokens)
}

func (c *request) RedactUserText(ctx context.Context, result model.Object) error {
	return c.redactText(ctx, result, c.Tx)
}

func (c *request) redactText(ctx context.Context, result model.Object, reader dal.TokenReader) error {
	registry := c.Registry
	var lengths []int
	legacy := false
	for _, registration := range registry {
		var count int
		if jsonx.Has(registration, "bearer_segments") {
			count = int(jsonx.Num(registration, "bearer_segments"))
		}
		legacy = legacy || count == 0
		if count > 1 && !slices.Contains(lengths, count) {
			lengths = append(lengths, count)
		}
	}
	issued := map[string]bool{}
	redact := func(value string) string {
		value = policy.RedactBearerText(value)
		value = policy.ReplaceBearerCandidates(value, func(candidate string) string {
			return policy.RedactBootstrapBearer(candidate, registry, lengths, legacy)
		})
		for _, candidate := range policy.FindIssuedTokens(value) {
			issued[policy.CollabDigest([]byte(candidate))] = false
		}
		return value
	}
	var visit func(value any)
	visit = func(value any) {
		switch value := value.(type) {
		case model.Object:
			for key, item := range value {
				switch key {
				case "name", "summary", "question", "instruction", "reason", "text", "cwd", "role", "session_name", "display_name", "title":
					if field, ok := item.(string); ok {
						value[key] = redact(field)
					}
				default:
					visit(item)
				}
			}
		case []model.Object:
			for _, item := range value {
				visit(item)
			}
		case []any:
			for _, item := range value {
				visit(item)
			}
		}
	}
	visit(result)
	if len(issued) == 0 {
		return nil
	}
	digests := make([]string, 0, len(issued))
	for digest := range issued {
		digests = append(digests, digest)
	}
	// Probe only the candidate digests, using the token table's primary key.
	matches, err := dal.MatchingIssuedTokens(ctx, reader, protocol.JSONBytes(digests))
	if err != nil {
		return err
	}
	for _, digest := range matches {
		issued[digest] = true
	}
	redact = func(value string) string {
		return policy.ReplaceIssuedTokens(value, func(candidate string) string {
			if issued[policy.CollabDigest([]byte(candidate))] {
				return "[redacted]"
			}
			return candidate
		})
	}
	visit(result)
	return nil
}
