package dal

import (
	"database/sql"

	"connie/internal/pkg/wirejson"
)

func ArtifactPublished(tx *sql.Tx, task string, artifactID any) *sql.Row {
	return tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_artifact WHERE task_id=? AND id=? AND bytes IS NOT NULL)", task, artifactID)
}

func ResultEvent(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND kind='result'", stream)
}

func ArtifactMetadata(tx *sql.Tx, task string, artifactID any) *sql.Row {
	return tx.QueryRow("SELECT metadata FROM collab_artifact WHERE task_id=? AND id=?", task, artifactID)
}

func PublishCollabArtifact(tx *sql.Tx, data []byte, task string, artifactID string) (sql.Result, error) {
	return tx.Exec("UPDATE collab_artifact SET bytes=? WHERE task_id=? AND id=? AND bytes IS NULL", data, task, artifactID)
}

func ArtifactTotals(tx *sql.Tx, task string) *sql.Row {
	return tx.QueryRow("SELECT COALESCE(SUM(json_extract(metadata,'$.size')),0),COUNT(*) FROM collab_artifact WHERE task_id=?", task)
}

func CreateCollabArtifact(tx *sql.Tx, task string, artifactID any, metadata []byte) (sql.Result, error) {
	return tx.Exec("INSERT INTO collab_artifact(task_id,id,metadata) VALUES(?,?,?)", task, artifactID, metadata)
}

func CooperativeQueue(tx *sql.Tx, worker any) ([]wirejson.Object, error) {
	return CollabRows(tx, `SELECT data FROM collab_task WHERE json_extract(data,'$.worker_id')=?
 AND json_extract(data,'$.execution_mode')='cooperative' AND json_extract(data,'$.state')='accepted'
 AND json_extract(data,'$.claim_id')=''`, worker)
}

func SpaceArtifacts(tx *sql.Tx, space, task string) ([]wirejson.Object, error) {
	query := `SELECT json_set(a.metadata,'$.published',CASE WHEN a.bytes IS NULL THEN json('false') ELSE json('true') END)
		FROM collab_artifact a JOIN collab_task t ON a.task_id=t.id WHERE json_extract(t.data,'$.space_id')=?`
	args := []any{space}
	if task != "" {
		query += " AND a.task_id=?"
		args = append(args, task)
	}
	return CollabRows(tx, query+" ORDER BY a.task_id,a.id", args...)
}
