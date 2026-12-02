package server

import (
	"database/sql"
	"errors"
)

func initializeCollab(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS collab_space(id TEXT PRIMARY KEY NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS collab_worker(id TEXT PRIMARY KEY NOT NULL, data TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS collab_worker_session ON collab_worker(
 json_extract(data,'$.daemon_id'), json_extract(data,'$.tool'), json_extract(data,'$.session_id')
) WHERE json_extract(data,'$.state') != 'detached';
CREATE TABLE IF NOT EXISTS collab_task(id TEXT PRIMARY KEY NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS collab_claim(id TEXT PRIMARY KEY NOT NULL, data TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS collab_claim_work ON collab_claim(json_extract(data,'$.work_id'));
CREATE TABLE IF NOT EXISTS collab_spawn(id TEXT PRIMARY KEY NOT NULL, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS collab_spawn_ready ON collab_spawn(json_extract(data,'$.expires_at'))
 WHERE json_extract(data,'$.state')='approved' AND json_extract(data,'$.launch_state')='not_started';
CREATE TABLE IF NOT EXISTS collab_token(id TEXT PRIMARY KEY NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS collab_request(
 subject TEXT NOT NULL, operation TEXT NOT NULL, request_id TEXT NOT NULL,
 hash TEXT NOT NULL, status INTEGER NOT NULL, response TEXT NOT NULL,
 PRIMARY KEY(subject,operation,request_id)
);
CREATE TABLE IF NOT EXISTS collab_event(
 cursor INTEGER PRIMARY KEY, space_id TEXT NOT NULL, stream TEXT NOT NULL,
 seq INTEGER NOT NULL, kind TEXT NOT NULL, data TEXT NOT NULL, UNIQUE(stream,seq)
);
CREATE TABLE IF NOT EXISTS collab_daemon(id TEXT PRIMARY KEY NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS collab_artifact(
 task_id TEXT NOT NULL, id TEXT NOT NULL, metadata TEXT NOT NULL, bytes BLOB,
 PRIMARY KEY(task_id,id)
);
CREATE TABLE IF NOT EXISTS collab_retained_registration(
 daemon_id TEXT NOT NULL, session_id TEXT NOT NULL, registration_hash TEXT NOT NULL,
 PRIMARY KEY(daemon_id,session_id,registration_hash));
CREATE INDEX IF NOT EXISTS collab_cooperative_inbox ON collab_event(
 space_id,json_extract(data,'$.cooperative_worker_id'),json_extract(data,'$.membership_epoch'),cursor
) WHERE json_extract(data,'$.cooperative_worker_id') IS NOT NULL;
CREATE INDEX IF NOT EXISTS collab_worker_tasks ON collab_task(
 json_extract(data,'$.space_id'),json_extract(data,'$.worker_id'),json_extract(data,'$.state'));
UPDATE collab_worker SET data=json_set(data,'$.attach_mode','controlled','$.identity_source','host_verified',
 '$.display_name','Codex · '||substr(id,1,8),'$.membership_epoch',1,
 '$.capabilities.self_pull',json('false'),'$.capabilities.self_report',json('true'))
 WHERE json_extract(data,'$.attach_mode') IS NULL AND json_extract(data,'$.capabilities.exclusive_turn')=1
 AND json_extract(data,'$.capabilities.input_busy')=1 AND json_extract(data,'$.capabilities.bind_existing')=1;
UPDATE collab_claim SET data=CASE WHEN json_extract(data,'$.kind')='wake' THEN
 json_set(data,'$.state','unknown','$.router_epoch',COALESCE(json_extract(data,'$.router_epoch'),0)+1)
 ELSE json_set(data,'$.state','unknown') END
 WHERE COALESCE(json_extract(data,'$.execution_mode'),'controlled')!='cooperative' AND json_extract(data,'$.state') IN ('claimed','started')
 AND (json_extract(data,'$.kind') IN ('task','wake') OR EXISTS(
 SELECT 1 FROM collab_spawn s WHERE s.id=json_extract(collab_claim.data,'$.spawn_id')
 AND json_extract(s.data,'$.launch_state')='claimed'));
UPDATE collab_task SET data=json_set(data,'$.state','unknown')
 WHERE json_extract(data,'$.state') IN ('accepted','running') AND json_extract(data,'$.claim_id') != '';
UPDATE collab_task SET data=json_set(data,'$.result_received',json('true'))
 WHERE NOT COALESCE(json_extract(data,'$.result_received'),0) AND EXISTS(
 SELECT 1 FROM collab_event WHERE stream='task:'||collab_task.id AND kind='result');
UPDATE collab_task SET data=json_set(data,'$.execution_stopped',json('true'))
 WHERE NOT COALESCE(json_extract(data,'$.execution_stopped'),0) AND EXISTS(
 SELECT 1 FROM collab_event WHERE stream='claim:'||json_extract(collab_task.data,'$.claim_id') AND
 (kind='stopped' OR (kind='reconcile' AND json_extract(data,'$.evidence.state') IN ('succeeded','failed','cancelled'))));
WITH dispatch_times AS (
 SELECT json_extract(data,'$.task.task_id') AS task_id, MIN(json_extract(data,'$.created_at')) AS at
 FROM collab_event WHERE kind='task' AND json_type(data,'$.created_at')='integer' GROUP BY 1
)
UPDATE collab_task AS t SET data=json_set(t.data,'$.created_at', dispatch_times.at)
 FROM dispatch_times WHERE t.id=dispatch_times.task_id AND json_extract(t.data,'$.created_at') IS NULL;
WITH result_times AS (
 SELECT json_extract(data,'$.task_id') AS task_id, MIN(json_extract(data,'$.created_at')) AS at
 FROM collab_event WHERE kind='result_available' AND json_type(data,'$.created_at')='integer' GROUP BY 1
)
UPDATE collab_task AS t SET data=json_set(t.data,'$.result_at', result_times.at)
 FROM result_times WHERE t.id=result_times.task_id AND json_extract(t.data,'$.result_at') IS NULL
 AND json_extract(t.data,'$.result_received')=1;
UPDATE collab_spawn SET data=json_set(data,'$.launch_state','unknown')
 WHERE json_extract(data,'$.launch_state')='claimed';
UPDATE collab_space SET data=json_set(data,'$.state','unknown')
 WHERE json_extract(data,'$.state') IN ('running','waiting_user');
`)
	if err != nil {
		return err
	}
	return initializeIM(tx)
}

func initializeIM(tx *sql.Tx) error {
	var legacy bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('collab_space_im'))
 AND NOT EXISTS(SELECT 1 FROM pragma_table_info('collab_space_im') WHERE name='provider')`).Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		if _, err := tx.Exec(`ALTER TABLE collab_space_im RENAME TO collab_space_im_legacy`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS collab_space_im(
 space_id TEXT PRIMARY KEY REFERENCES collab_space(id), provider TEXT NOT NULL, bot_id TEXT NOT NULL, chat_id TEXT NOT NULL,
 revision TEXT NOT NULL, data TEXT NOT NULL, UNIQUE(provider,bot_id,chat_id)
) STRICT`); err != nil {
		return err
	}
	if !legacy {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO collab_space_im(space_id,provider,bot_id,chat_id,revision,data)
 SELECT space_id,json_extract(data,'$.provider'),bot_id,chat_id,revision,data FROM collab_space_im_legacy;
 DROP TABLE collab_space_im_legacy`)
	return err
}

type collabTable string

const (
	spaces  collabTable = "collab_space"
	workers collabTable = "collab_worker"
	tasks   collabTable = "collab_task"
	claims  collabTable = "collab_claim"
	spawns  collabTable = "collab_spawn"
	tokens  collabTable = "collab_token"
	daemons collabTable = "collab_daemon"
)

func collabObject(raw []byte) (Object, error) {
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	o, ok := v.(Object)
	if !ok {
		return nil, invalid
	}
	return o, nil
}

func collabGet(tx *sql.Tx, table collabTable, key string) (Object, error) {
	value, err := collabRecord(tx, table, key)
	if err == nil && table == spaces && has(value, "deleted_at") {
		return nil, notFound
	}
	return value, err
}

func collabRecord(tx *sql.Tx, table collabTable, key string) (Object, error) {
	var raw []byte
	err := tx.QueryRow("SELECT data FROM "+string(table)+" WHERE id=?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	return collabObject(raw)
}

func collabSave(tx *sql.Tx, table collabTable, key string, value Object) error {
	_, err := tx.Exec("INSERT INTO "+string(table)+"(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", key, jsonBytes(value))
	return err
}

func collabRows(tx *sql.Tx, query string, args ...any) ([]Object, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Object{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		o, err := collabObject(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, o)
	}
	return result, rows.Err()
}

func collabList(tx *sql.Tx, table collabTable, space string) ([]Object, error) {
	return collabRows(tx, "SELECT data FROM "+string(table)+" WHERE json_extract(data,'$.space_id')=? ORDER BY id", space)
}

func (c *collabCall) event(stream, kind, space string, seq int64, data Object) (Object, error) {
	var last int64
	if err := c.tx.QueryRow("SELECT COALESCE(MAX(seq),0) FROM collab_event WHERE stream=?", stream).Scan(&last); err != nil {
		return nil, err
	}
	if seq == 0 {
		seq = last + 1
	}
	reply := Object{"last_seq": last}
	if seq <= last {
		var prior string
		err := c.tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND seq=? AND kind=?", stream, seq, kind).Scan(&prior)
		if errors.Is(err, sql.ErrNoRows) || err == nil && prior != string(jsonBytes(data)) {
			return nil, eventConflict
		}
		return reply, err
	}
	if seq != last+1 {
		return nil, sequenceGap
	}
	_, err := c.tx.Exec("INSERT INTO collab_event(space_id,stream,seq,kind,data) VALUES(?,?,?,?,?)", space, stream, seq, kind, jsonBytes(data))
	reply["last_seq"] = seq
	return reply, err
}
