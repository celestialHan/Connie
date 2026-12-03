package dal

import (
	"database/sql"
)

func ReplayRequest(tx *sql.Tx, subject string, operation string, requestID string) *sql.Row {
	return tx.QueryRow("SELECT hash,response FROM collab_request WHERE subject=? AND operation=? AND request_id=?", subject, operation, requestID)
}

func SaveRequest(tx *sql.Tx, subject string, operation string, requestID string, hash string, status int, response []byte) (sql.Result, error) {
	return tx.Exec("INSERT INTO collab_request VALUES(?,?,?,?,?,?)", subject, operation, requestID, hash, status, response)
}
