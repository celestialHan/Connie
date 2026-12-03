package service

import (
	"context"
	"database/sql"
	"slices"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

// Redact only the outgoing user projection. Stored events and role responses
// retain their original content, and binding hashes and identifiers are untouched.
func (c *Request) RedactUserResponse(ctx context.Context, result model.Object) error {
	return c.RedactUserText(ctx, result, c.QueryContext)
}

func (c *Request) RedactUserText(ctx context.Context, result model.Object, query func(ctx context.Context, query string, args ...any) (*sql.Rows, error)) error {
	registry := c.Registry
	var lengths []int
	legacy := false
	for _, registration := range registry {
		var count int
		if wirejson.Has(registration, "bearer_segments") {
			count = int(wirejson.Num(registration, "bearer_segments"))
		}
		legacy = legacy || count == 0
		if count > 1 && !slices.Contains(lengths, count) {
			lengths = append(lengths, count)
		}
	}
	issued := map[string]bool{}
	redact := func(value string) string {
		value = collab.CollabBearerText.ReplaceAllString(value, "[redacted]")
		value = collab.CollabBearerCandidate.ReplaceAllStringFunc(value, func(candidate string) string {
			return collab.RedactBootstrapBearer(candidate, registry, lengths, legacy)
		})
		for _, candidate := range collab.CollabIssuedToken.FindAllString(value, -1) {
			issued[collab.CollabDigest([]byte(candidate))] = false
		}
		return value
	}
	var visit func(value any)
	visit = func(value any) {
		switch value := value.(type) {
		case model.Object:
			for key, item := range value {
				switch key {
				case "goal", "summary", "question", "instruction", "reason", "text", "cwd", "role", "session_name", "display_name", "title":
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
	rows, err := dal.MatchingIssuedTokens(ctx, query, wirejson.JSONBytes(digests))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return err
		}
		issued[digest] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	redact = func(value string) string {
		return collab.CollabIssuedToken.ReplaceAllStringFunc(value, func(candidate string) string {
			if issued[collab.CollabDigest([]byte(candidate))] {
				return "[redacted]"
			}
			return candidate
		})
	}
	visit(result)
	return nil
}
