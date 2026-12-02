package mock

import (
	"database/sql"
	"errors"

	"connie/internal/server/model"
)

// Legacy unclassified rows remain mock-compatible, without changing their tag.
const taskPartition = "source_kind IN ('fixture','unknown')"

func LoadTask(tx *sql.Tx, id string) ([]byte, error) {
	var raw []byte
	err := tx.QueryRow("SELECT state FROM task WHERE id=? AND "+taskPartition, []byte(id)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.NotFound
	}
	if err != nil {
		return nil, err
	}
	return raw, nil
}
func SaveTask(tx *sql.Tx, id string, raw []byte) error {
	result, err := tx.Exec("UPDATE task SET state=? WHERE id=? AND "+taskPartition, raw, []byte(id))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return model.NotFound
	}
	return err
}

func TaskRows(tx *sql.Tx, executor, agent string) (*sql.Rows, error) {
	return tx.Query("SELECT state FROM task WHERE executor_id=? AND agent_id=? AND "+taskPartition+" ORDER BY id", []byte(executor), []byte(agent))
}

func TaskExists(tx *sql.Tx, id, source string) (bool, error) {
	var exists bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM task WHERE id=? OR source_ref=?)", []byte(id), []byte(source)).Scan(&exists)
	return exists, err
}

func CreateTask(tx *sql.Tx, id, source, executor, agent string, raw []byte) error {
	_, err := tx.Exec("INSERT INTO task(id,source_ref,executor_id,agent_id,state,source_kind) VALUES(?,?,?,?,?,'fixture')",
		[]byte(id), []byte(source), []byte(executor), []byte(agent), raw)
	return err
}

func CreateManifest(tx *sql.Tx, taskID, id, hash string, size int64, media, ref string) error {
	_, err := tx.Exec("INSERT INTO artifact(task_id,id,hash,size,media,local_ref) VALUES(?,?,?,?,?,?)", []byte(taskID), []byte(id), hash, size, media, []byte(ref))
	return err
}
