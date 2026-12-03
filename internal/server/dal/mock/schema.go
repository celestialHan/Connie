package mock

import (
	"database/sql"
)

func Initialize(tx *sql.Tx, registry map[string][]string) (bool, error) {
	var existing bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='task')").Scan(&existing); err != nil {
		return false, err
	}
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS agent (
	executor_id BLOB NOT NULL, id BLOB NOT NULL, PRIMARY KEY (executor_id,id)
);
CREATE TABLE IF NOT EXISTS task (
	id BLOB PRIMARY KEY NOT NULL, source_ref BLOB NOT NULL UNIQUE,
	executor_id BLOB NOT NULL, agent_id BLOB NOT NULL, state BLOB NOT NULL,
	FOREIGN KEY (executor_id,agent_id) REFERENCES agent(executor_id,id)
);
CREATE INDEX IF NOT EXISTS task_agent ON task(executor_id,agent_id,id);
CREATE TABLE IF NOT EXISTS artifact (
	task_id BLOB NOT NULL REFERENCES task(id), id BLOB NOT NULL, hash TEXT NOT NULL,
	size INTEGER NOT NULL, media TEXT NOT NULL, local_ref BLOB, storage_key TEXT,
	PRIMARY KEY(task_id,id)
);`)
	if err != nil {
		return false, err
	}
	if err := migrateObserverSource(tx); err != nil {
		return false, err
	}
	for executor, agents := range registry {
		for _, agent := range agents {
			if _, err := tx.Exec("INSERT INTO agent(executor_id,id) VALUES(?,?) ON CONFLICT DO NOTHING", []byte(executor), []byte(agent)); err != nil {
				return false, err
			}
		}
	}
	return existing, nil
}

func migrateObserverSource(tx *sql.Tx) error {
	var exists bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('task') WHERE name='source_kind')").Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		_, err = tx.Exec("ALTER TABLE task ADD COLUMN source_kind TEXT NOT NULL DEFAULT 'unknown' CHECK (source_kind IN ('unknown','fixture','production'))")
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec("CREATE INDEX IF NOT EXISTS task_source_kind_id ON task(source_kind,id)")
	return err
}
