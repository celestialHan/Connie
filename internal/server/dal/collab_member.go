package dal

import (
	"database/sql"

	"connie/internal/infra/jsonx"
)

func ControlledAttachProof(tx *sql.Tx, taskID string, claimID any, grantID any, cwd any) *sql.Row {
	return tx.QueryRow(`SELECT json_extract(data,'$.attach_proof_hash') FROM collab_token
						WHERE json_extract(data,'$.task_id')=? AND json_extract(data,'$.claim_id')=?
						AND json_extract(data,'$.grant_id')=? AND json_extract(data,'$.cwd')=?
						AND json_extract(data,'$.attach_proof_hash') IS NOT NULL LIMIT 1`, taskID, claimID, grantID, cwd)
}

func UnsettledWorkerTasks(tx *sql.Tx, space string, worker string, workerAgain string) *sql.Row {
	return tx.QueryRow(`SELECT count(*) FROM collab_task WHERE json_extract(data,'$.space_id')=? AND
	(?='' OR json_extract(data,'$.worker_id')=?) AND json_extract(data,'$.state') IN ('accepted','running','unknown')`, space, worker, workerAgain)
}

func ActiveSessionCount(tx *sql.Tx, daemon any, agentType any, session any) *sql.Row {
	return tx.QueryRow(`SELECT count(*) FROM collab_worker WHERE json_extract(data,'$.daemon_id')=? AND
	json_extract(data,'$.tool')=? AND json_extract(data,'$.session_id')=? AND json_extract(data,'$.state')!='detached'`, daemon, agentType, session)
}

func InFlightWorkerTasks(tx *sql.Tx, space any, worker string, workerAgain string) *sql.Row {
	return tx.QueryRow(`SELECT count(*) FROM collab_task WHERE json_extract(data,'$.space_id')=? AND
	(?='' OR json_extract(data,'$.worker_id')=?) AND json_extract(data,'$.claim_id')!=''
	AND json_extract(data,'$.state') IN ('accepted','running','unknown')`, space, worker, workerAgain)
}

func ActiveDaemonSpaces(tx *sql.Tx, daemon string) *sql.Row {
	return tx.QueryRow(`SELECT count(*) FROM collab_space WHERE json_extract(data,'$.daemon_id')=? AND json_extract(data,'$.state') IN ('running','waiting_user','unknown')`, daemon)
}

func HasWorkerClaim(tx *sql.Tx, worker any) *sql.Row {
	return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_task WHERE json_extract(data,'$.worker_id')=? AND json_extract(data,'$.claim_id')!='' AND json_extract(data,'$.state') IN ('accepted','running','unknown'))`, worker)
}

func EventData(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow(`SELECT data FROM collab_event WHERE stream=?`, stream)
}

func LastEventSequence(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow("SELECT COALESCE(MAX(seq),0) FROM collab_event WHERE stream=?", stream)
}

func StoppedEvent(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow("SELECT data FROM collab_event WHERE stream=? AND kind='stopped' ORDER BY seq LIMIT 1", stream)
}

func PendingApprovals(tx *sql.Tx, owner any) ([]jsonx.Object, error) {
	return CollabRows(tx, `SELECT p.data FROM collab_spawn p JOIN collab_space s ON json_extract(p.data,'$.space_id')=s.id
	WHERE json_extract(s.data,'$.owner_id')=? AND json_extract(s.data,'$.deleted_at') IS NULL
	AND json_extract(p.data,'$.state')='pending' ORDER BY p.id`, owner)
}

func RegistrationHistory(tx *sql.Tx, daemon any, session string) *sql.Row {
	return tx.QueryRow(`SELECT COALESCE(MAX(json_extract(data,'$.membership_epoch')),0),
 COALESCE(SUM(json_extract(data,'$.state')!='detached'),0) FROM collab_worker
 WHERE json_extract(data,'$.daemon_id')=? AND json_extract(data,'$.session_id')=?`, daemon, session)
}

func HasRetainedRegistration(tx *sql.Tx, daemon any, session string, registration any) *sql.Row {
	return tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_retained_registration WHERE daemon_id=? AND session_id=? AND registration_hash=?)", daemon, session, registration)
}

func RetainRegistration(tx *sql.Tx, daemon any, session string, registration any) (sql.Result, error) {
	return tx.Exec("INSERT INTO collab_retained_registration VALUES(?,?,?)", daemon, session, registration)
}

func ProjectedWorkers(tx *sql.Tx, space, worker string) ([]jsonx.Object, error) {
	return CollabRows(tx, `SELECT json_set(w.data,
		'$.role', (SELECT json_extract(s.data,'$.role') FROM collab_spawn s
			WHERE json_extract(s.data,'$.space_id')=? AND json_extract(s.data,'$.worker_id')=w.id
			ORDER BY json_extract(s.data,'$.expires_at') DESC, s.id LIMIT 1),
		'$.title', (SELECT json_extract(t.data,'$.title') FROM collab_task t
			WHERE json_extract(t.data,'$.space_id')=? AND json_extract(t.data,'$.worker_id')=w.id
			AND json_extract(t.data,'$.state') IN ('running','accepted','unknown')
			AND json_type(t.data,'$.title')='text'
			ORDER BY CASE json_extract(t.data,'$.state') WHEN 'running' THEN 0 WHEN 'accepted' THEN 1 ELSE 2 END,
			t.id LIMIT 1))
		FROM collab_worker w WHERE json_extract(w.data,'$.space_id')=?
		AND json_extract(w.data,'$.removed_at') IS NULL AND (?='' OR w.id=?) ORDER BY w.id`, space, space, space, worker, worker)
}

func EventWaterline(tx *sql.Tx, daemon any, owner any) *sql.Row {
	return tx.QueryRow(`SELECT COALESCE(MAX(e.cursor),0) FROM collab_event e JOIN collab_space s ON s.id=e.space_id
    WHERE json_extract(e.data,'$.daemon_id')=? AND json_extract(s.data,'$.owner_id')=?`, daemon, owner)
}

func EventCandidates(tx *sql.Tx, position int64, after int64, upper int64, spawnPosition int64, spawnUpper int64, spawnAfter int64, now int64, deliveryPosition int64, deliveryUpper int64, daemon any, owner any, limit int) ([]jsonx.Object, error) {
	return CollabRows(tx, `WITH candidates AS (
			SELECT cursor, space_id, data FROM collab_event
			WHERE cursor>max(?,?) AND cursor<=? AND kind NOT IN ('spawn','worker_message_notice')
			UNION ALL
			SELECT e.cursor, e.space_id, e.data FROM collab_event e
			WHERE e.cursor>? AND e.cursor<=min(?,?) AND e.kind IN ('task','wake')
			AND json_extract(e.data,'$.cooperative_worker_id') IS NULL
			AND COALESCE(json_extract(e.data,'$.notification_only'),0)=0
			AND NOT EXISTS (SELECT 1 FROM collab_claim c WHERE json_extract(c.data,'$.work_id')=json_extract(e.data,'$.work_id'))
			UNION ALL
			SELECT e.cursor, e.space_id, e.data FROM collab_spawn p
			JOIN collab_event e ON e.stream='notice:'||json_extract(p.data,'$.work_id') AND e.seq=1
			WHERE json_extract(p.data,'$.state')='approved' AND json_extract(p.data,'$.launch_state')='not_started'
			AND json_extract(p.data,'$.expires_at')>? AND e.cursor>? AND e.cursor<=?
		)
		SELECT json_object('cursor',e.cursor) FROM candidates e JOIN collab_space s ON s.id=e.space_id
		WHERE json_extract(e.data,'$.daemon_id')=? AND json_extract(s.data,'$.owner_id')=?
		AND json_extract(s.data,'$.deleted_at') IS NULL
		ORDER BY e.cursor LIMIT ?`, position, after, upper, spawnPosition, spawnUpper, spawnAfter, now, deliveryPosition, deliveryUpper, daemon, owner, limit)
}

func EventClaims(tx *sql.Tx, after string, daemon any, owner any, limit int) ([]jsonx.Object, error) {
	return CollabRows(tx, `SELECT cl.data FROM collab_claim cl
    JOIN collab_space s ON s.id=json_extract(cl.data,'$.space_id')
    WHERE cl.id>? AND json_extract(cl.data,'$.daemon_id')=? AND json_extract(s.data,'$.owner_id')=?
    AND COALESCE(json_extract(cl.data,'$.execution_mode'),'controlled')!='cooperative'
    AND json_extract(cl.data,'$.state') NOT IN ('completed','failed') ORDER BY cl.id LIMIT ?`, after, daemon, owner, limit)
}

func EventDelivery(tx *sql.Tx, cursor int64, daemon any, owner any) *sql.Row {
	return tx.QueryRow(`SELECT json_set(e.data,'$.cursor',e.cursor) FROM collab_event e
		JOIN collab_space s ON s.id=e.space_id WHERE e.cursor=? AND e.kind!='worker_message_notice' AND
		json_extract(e.data,'$.daemon_id')=? AND json_extract(s.data,'$.owner_id')=?`, cursor, daemon, owner)
}

func CancelUnclaimedControlledWorkerTasks(tx *sql.Tx, now int64, space, worker string) (sql.Result, error) {
	return tx.Exec(`UPDATE collab_task SET data=json_set(data,'$.state','cancelled',
		'$.queued',json('false'),'$.cancel_requested',json('true'),'$.revoked_before_start',json('true'),'$.finished_at',?)
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.worker_id')=?
		AND COALESCE(json_extract(data,'$.execution_mode'),'controlled')!='cooperative'
		AND json_extract(data,'$.state')='accepted' AND COALESCE(json_extract(data,'$.claim_id'),'')=''`, now, space, worker)
}

func RejectUnstartedWorkerSpawns(tx *sql.Tx, space, worker string) (sql.Result, error) {
	return tx.Exec(`UPDATE collab_spawn SET data=json_set(data,'$.state','rejected')
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.worker_id')=?
		AND json_extract(data,'$.launch_state')='not_started' AND json_extract(data,'$.state') IN ('pending','approved')`, space, worker)
}

func VisibleWorkers(tx *sql.Tx, space string) ([]jsonx.Object, error) {
	return CollabRows(tx, `SELECT data FROM collab_worker WHERE json_extract(data,'$.space_id')=?
		AND json_extract(data,'$.removed_at') IS NULL ORDER BY id`, space)
}

func HasRevokedWorkerTask(tx *sql.Tx, task string) *sql.Row {
	return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_task WHERE id=?
		AND json_extract(data,'$.state')='cancelled' AND json_extract(data,'$.revoked_before_start')=1)`, task)
}
