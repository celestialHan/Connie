package dal

import (
	"context"
	"database/sql"
)

// TokenReader supports both the current transaction and post-commit reads.
type TokenReader interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func MatchingIssuedTokens(ctx context.Context, reader TokenReader, candidates []byte) ([]string, error) {
	rows, err := reader.QueryContext(ctx, `SELECT token.id FROM json_each(?) AS candidate
		CROSS JOIN collab_token AS token ON token.id = candidate.value`, string(candidates))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var digests []string
	for rows.Next() {
		var digest string
		if err := rows.Scan(&digest); err != nil {
			return nil, err
		}
		digests = append(digests, digest)
	}
	return digests, rows.Err()
}
