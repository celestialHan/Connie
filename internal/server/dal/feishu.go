package dal

import (
	"database/sql"
)

func ConsumeFeishuNonce(tx *sql.Tx, appID, nonce string, expires, current int64) (bool, error) {
	if _, err := tx.Exec("DELETE FROM feishu_nonce WHERE expires_at < ?", current); err != nil {
		return false, err
	}
	result, err := tx.Exec(`INSERT INTO feishu_nonce(app_id,nonce,expires_at) VALUES(?,?,?)
ON CONFLICT(app_id,nonce) DO NOTHING`, appID, nonce, expires)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return count > 0, nil
}
