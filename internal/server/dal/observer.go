package dal

import (
	"context"
	"database/sql"
)

const observerListState = "CASE WHEN length(state) <= ? THEN state END"

func BeginObservation(ctx context.Context, db *sql.DB) (*sql.Tx, error) {
	return db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
}
func ObservationRows(ctx context.Context, tx *sql.Tx, maxState int, connected bool) (*sql.Rows, error) {
	return tx.QueryContext(ctx, "SELECT id, "+observerListState+" FROM task WHERE source_kind='production' AND ? ORDER BY id", maxState, connected)
}
func ObservationIDs(ctx context.Context, tx *sql.Tx, connected bool) (*sql.Rows, error) {
	return tx.QueryContext(ctx, "SELECT id FROM task WHERE source_kind='production' AND ?", connected)
}
func ObservationState(ctx context.Context, tx *sql.Tx, maxState int, id []byte) *sql.Row {
	return tx.QueryRowContext(ctx, "SELECT "+observerListState+" FROM task WHERE source_kind='production' AND id=?", maxState, id)
}
