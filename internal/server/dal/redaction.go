package dal

import (
	"context"
	"database/sql"
)

type QueryContext func(context.Context, string, ...any) (*sql.Rows, error)

func MatchingIssuedTokens(ctx context.Context, query QueryContext, candidates []byte) (*sql.Rows, error) {
	return query(ctx, `SELECT token.id FROM json_each(?) AS candidate
		CROSS JOIN collab_token AS token ON token.id = candidate.value`, string(candidates))
}
