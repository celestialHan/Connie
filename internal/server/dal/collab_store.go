package dal

import (
	"database/sql"
	"errors"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
)

// ResetDaemonWakeupCapabilities awaits a fresh declaration in this Server generation.
func ResetDaemonWakeupCapabilities(tx *sql.Tx) error {
	_, err := tx.Exec(`UPDATE collab_daemon
		SET data=json_set(data,'$.ws_wakeup',json('false'),'$.http_fallback',json('true'))
		WHERE json_type(data,'$.ws_wakeup') IS NOT 'false' OR json_type(data,'$.http_fallback') IS NOT 'true'`)
	return err
}

func InitializeCollab(tx *sql.Tx) error {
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
CREATE TABLE IF NOT EXISTS collab_message_attachment(
 space_id TEXT NOT NULL, message_id TEXT NOT NULL, id TEXT NOT NULL, metadata TEXT NOT NULL, storage_key TEXT NOT NULL,
 PRIMARY KEY(space_id,message_id,id)
);
CREATE TABLE IF NOT EXISTS collab_artifact(
 task_id TEXT NOT NULL, id TEXT NOT NULL, metadata TEXT NOT NULL, bytes BLOB,
 PRIMARY KEY(task_id,id)
);
CREATE TABLE IF NOT EXISTS collab_retained_registration(
 daemon_id TEXT NOT NULL, session_id TEXT NOT NULL, registration_hash TEXT NOT NULL,
 PRIMARY KEY(daemon_id,session_id,registration_hash));
DROP INDEX IF EXISTS collab_cooperative_inbox;
DROP INDEX IF EXISTS collab_member_inbox;
CREATE INDEX IF NOT EXISTS collab_worker_inbox ON collab_event(space_id,` + InboxRecipient + `,` + InboxEpoch + `,cursor)
 WHERE ` + InboxRecipient + ` IS NOT NULL;
DROP INDEX IF EXISTS collab_router_inbox;
DROP INDEX IF EXISTS collab_router_inbox_v2;
CREATE INDEX IF NOT EXISTS collab_router_inbox_v3 ON collab_event(space_id,cursor)
 WHERE ` + RouterInboxEvent + `;
CREATE INDEX IF NOT EXISTS collab_worker_tasks ON collab_task(
 json_extract(data,'$.space_id'),json_extract(data,'$.worker_id'),json_extract(data,'$.state'));
UPDATE collab_worker SET data=json_set(data,'$.attach_mode','controlled','$.identity_source','host_verified',
 '$.display_name','Codex · '||substr(id,1,8),'$.membership_epoch',1,
 '$.capabilities.self_pull',json('false'),'$.capabilities.self_report',json('true'))
 WHERE json_extract(data,'$.attach_mode') IS NULL AND json_extract(data,'$.capabilities.exclusive_turn')=1
 AND json_extract(data,'$.capabilities.input_busy')=1 AND json_extract(data,'$.capabilities.bind_existing')=1;
-- Remove the obsolete scheduling hint from memberships created before this version.
UPDATE collab_worker SET data=json_remove(data,'$.execution_eligible')
 WHERE json_type(data,'$.execution_eligible') IS NOT NULL;
UPDATE collab_claim SET data=CASE WHEN json_extract(data,'$.kind')='wake' THEN
 json_set(data,'$.state','unknown','$.router_epoch',COALESCE(json_extract(data,'$.router_epoch'),0)+1)
 ELSE json_set(data,'$.state','unknown') END
 WHERE COALESCE(json_extract(data,'$.execution_mode'),'controlled')!='cooperative' AND json_extract(data,'$.state') IN ('claimed','started')
 AND (json_extract(data,'$.kind') IN ('task','wake') OR EXISTS(
 SELECT 1 FROM collab_spawn s WHERE s.id=json_extract(collab_claim.data,'$.spawn_id')
 AND json_extract(s.data,'$.launch_state')='claimed'));
-- Legacy Worker-driven revocation is cleared for proof-based Router recovery.
UPDATE collab_claim SET data=json_remove(data,'$.rewake_required')
 WHERE json_extract(data,'$.kind')='wake' AND json_extract(data,'$.state')='unknown'
 AND json_extract(data,'$.rewake_required')=1;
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
-- As in NormalizeSpaceRecord, keep an existing name and remove the legacy goal.
UPDATE collab_space SET data=CASE WHEN json_type(data,'$.goal') IS NOT NULL THEN
 json_remove(json_insert(json_set(data,'$.state','unknown'),'$.name',data -> '$.goal'),'$.goal')
 ELSE json_set(data,'$.state','unknown') END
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

type CollabTable string

const (
	Spaces  CollabTable = "collab_space"
	Workers CollabTable = "collab_worker"
	Tasks   CollabTable = "collab_task"
	Claims  CollabTable = "collab_claim"
	Spawns  CollabTable = "collab_spawn"
	Tokens  CollabTable = "collab_token"
	Daemons CollabTable = "collab_daemon"
)

func CollabObject(raw []byte) (wirejson.Object, error) {
	v, err := wirejson.Decode(raw)
	if err != nil {
		return nil, err
	}
	o, ok := v.(wirejson.Object)
	if !ok {
		return nil, model.Invalid
	}
	return o, nil
}

func CollabGet(tx *sql.Tx, table CollabTable, key string) (wirejson.Object, error) {
	value, err := CollabRecord(tx, table, key)
	if err == nil && table == Spaces && wirejson.Has(value, "deleted_at") {
		return nil, model.NotFound
	}
	return value, err
}

func CollabRecord(tx *sql.Tx, table CollabTable, key string) (wirejson.Object, error) {
	var raw []byte
	err := tx.QueryRow("SELECT data FROM "+string(table)+" WHERE id=?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.NotFound
	}
	if err != nil {
		return nil, err
	}
	value, err := CollabObject(raw)
	if err == nil && table == Spaces {
		NormalizeSpaceRecord(value)
	}
	return value, err
}

func CollabSave(tx *sql.Tx, table CollabTable, key string, value wirejson.Object) error {
	if table == Spaces {
		NormalizeSpaceRecord(value)
	}
	_, err := tx.Exec("INSERT INTO "+string(table)+"(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", key, wirejson.JSONBytes(value))
	return err
}

func CollabRows(tx *sql.Tx, query string, args ...any) ([]wirejson.Object, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []wirejson.Object{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		o, err := CollabObject(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, o)
	}
	return result, rows.Err()
}

func CollabList(tx *sql.Tx, table CollabTable, space string) ([]wirejson.Object, error) {
	return CollabRows(tx, "SELECT data FROM "+string(table)+" WHERE json_extract(data,'$.space_id')=? ORDER BY id", space)
}

const InboxRecipient = `json_extract(data,'$.inbox_worker_id')`
const InboxEpoch = `json_extract(data,'$.membership_epoch')`

// Router mail is scoped to the space so it remains readable after a Router rebind.
const RouterInboxEvent = `(kind IN ('question','result_available','worker_ready')
  OR (kind IN ('message','reply','worker_message_notice') AND json_extract(data,'$.target_role')='router'))`
const InboxRead = `EXISTS (SELECT 1 FROM collab_event ack WHERE ack.stream='cooperative-ack:'||e.stream
  AND ack.seq=1 AND ack.kind='read' AND ack.space_id=e.space_id
  AND json_extract(ack.data,'$.item_id')=json_extract(e.data,'$.work_id'))`

func AppendEvent(tx *sql.Tx, stream, kind, space string, seq int64, data wirejson.Object) (wirejson.Object, bool, error) {
	var last int64
	if err := tx.QueryRow("SELECT COALESCE(MAX(seq),0) FROM collab_event WHERE stream=?", stream).Scan(&last); err != nil {
		return nil, false, err
	}
	if seq == 0 {
		seq = last + 1
	}
	reply := wirejson.Object{"last_seq": last}
	if seq <= last {
		var prior string
		err := tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND seq=? AND kind=?", stream, seq, kind).Scan(&prior)
		if errors.Is(err, sql.ErrNoRows) || err == nil && prior != string(wirejson.JSONBytes(data)) {
			return nil, false, model.EventConflict
		}
		return reply, false, err
	}
	if seq != last+1 {
		return nil, false, model.SequenceGap
	}
	_, err := tx.Exec("INSERT INTO collab_event(space_id,stream,seq,kind,data) VALUES(?,?,?,?,?)", space, stream, seq, kind, wirejson.JSONBytes(data))
	reply["last_seq"] = seq
	return reply, err == nil, err
}

func InsertMessageAttachment(tx *sql.Tx, space, message, id string, image model.MessageImage) error {
	_, err := tx.Exec(`INSERT INTO collab_message_attachment(space_id,message_id,id,metadata,storage_key)
		VALUES(?,?,?,?,?)`, space, message, id, wirejson.JSONBytes(image.Metadata), image.StorageKey)
	return err
}

func ReadMessageAttachment(tx *sql.Tx, space, message, id string) (model.MessageImage, error) {
	var image model.MessageImage
	var metadata []byte
	err := tx.QueryRow(`SELECT metadata,storage_key FROM collab_message_attachment
		WHERE space_id=? AND message_id=? AND id=?`, space, message, id).Scan(&metadata, &image.StorageKey)
	if err != nil {
		return model.MessageImage{}, err
	}
	image.Metadata, err = CollabObject(metadata)
	return image, err
}
