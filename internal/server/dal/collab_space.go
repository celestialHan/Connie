package dal

import (
	"database/sql"

	"connie/internal/pkg/wirejson"
)

func TaskResults(tx *sql.Tx, stream string) ([]wirejson.Object, error) {
	return CollabRows(tx, `SELECT data FROM collab_event WHERE stream=? AND kind='result' ORDER BY seq`, stream)
}

func SpaceEvents(tx *sql.Tx, space string, after int64, limit int) ([]wirejson.Object, error) {
	return CollabRows(tx, `SELECT json_object('cursor',cursor,'kind',kind,'seq',seq,'data',json(data)) FROM collab_event WHERE space_id=? AND cursor>?
		AND json_extract(data,'$.mention_message_id') IS NULL ORDER BY cursor LIMIT ?`, space, after, limit)
}

func CompleteRouterWakeClaims(tx *sql.Tx, space string) (sql.Result, error) {
	return tx.Exec(`UPDATE collab_claim SET data=json_set(data,'$.state','completed')
			WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.kind')='wake'`, space)
}

func AttachedWorkerCount(tx *sql.Tx, space string) *sql.Row {
	return tx.QueryRow(`SELECT count(*) FROM collab_worker WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='attached'`, space)
}

// HasReadyRouterWake checks for previously queued work when a space becomes
// ready or a Daemon frees a slot under its concurrent Router limit.
func HasReadyRouterWake(tx *sql.Tx, daemon string) *sql.Row {
	return tx.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM collab_event e JOIN collab_space s ON s.id=e.space_id
		WHERE e.kind='wake' AND json_extract(e.data,'$.daemon_id')=?
		AND json_extract(s.data,'$.state')='ready' AND json_extract(s.data,'$.deleted_at') IS NULL
		AND COALESCE(json_extract(e.data,'$.notification_only'),0)=0
		AND NOT EXISTS(SELECT 1 FROM collab_claim cl WHERE json_extract(cl.data,'$.work_id')=json_extract(e.data,'$.work_id'))
	)`, daemon)
}

func HasRouterWake(tx *sql.Tx, space string, claim string) *sql.Row {
	return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_event
		WHERE space_id=? AND kind='wake' AND COALESCE(json_extract(data,'$.notification_only'),0)=0
		AND COALESCE(json_extract(data,'$.previous_claim_id'),'')=?
		AND NOT EXISTS(SELECT 1 FROM collab_claim WHERE json_extract(collab_claim.data,'$.work_id')=json_extract(collab_event.data,'$.work_id')))`, space, claim)
}

func LatestRouterClaim(tx *sql.Tx, space string) ([]wirejson.Object, error) {
	return CollabRows(tx, `SELECT cl.data FROM collab_event e
		JOIN collab_claim cl ON cl.id=json_extract(e.data,'$.work_id')
		WHERE e.space_id=? AND e.kind='wake' ORDER BY e.cursor DESC LIMIT 1`, space)
}

func HasUnresolvedTasks(tx *sql.Tx, space any) *sql.Row {
	return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_task
				WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='unknown')`, space)
}

func RouterSettlementCounts(tx *sql.Tx, space any) *sql.Row {
	return tx.QueryRow(`SELECT count(*) FILTER (WHERE json_extract(data,'$.state')='unknown'),
			count(*) FILTER (WHERE json_extract(data,'$.state')='running' OR (json_extract(data,'$.state')='accepted' AND json_extract(data,'$.claim_id')!='')) FROM collab_task WHERE json_extract(data,'$.space_id')=?`, space)
}

func SpaceSettlementCounts(tx *sql.Tx, taskSpace any, decisionSpace any) *sql.Row {
	return tx.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM collab_task WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='unknown'),
		EXISTS(SELECT 1 FROM collab_worker WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')='attached')`, taskSpace, decisionSpace)
}

func UserSpaces(tx *sql.Tx, owner any) ([]wirejson.Object, error) {
	items, err := CollabRows(tx, `SELECT data FROM collab_space
			WHERE json_extract(data,'$.owner_id')=? AND json_extract(data,'$.deleted_at') IS NULL ORDER BY id`, owner)
	for _, item := range items {
		NormalizeSpaceRecord(item)
	}
	return items, err
}

// NormalizeSpaceRecord upgrades legacy project names when reading and before saving.
func NormalizeSpaceRecord(space wirejson.Object) {
	if !wirejson.Has(space, "name") && wirejson.Has(space, "goal") {
		space["name"] = space["goal"]
	}
	delete(space, "goal")
}

func FirstTaskResult(tx *sql.Tx, stream string) ([]wirejson.Object, error) {
	return CollabRows(tx, "SELECT data FROM collab_event WHERE stream=? AND kind='result' ORDER BY seq LIMIT 1", stream)
}

func HasUnsettledSpawns(tx *sql.Tx, space string) *sql.Row {
	return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_spawn WHERE json_extract(data,'$.space_id')=?
		AND (json_extract(data,'$.launch_state') IN ('claimed','unknown')
			OR (json_extract(data,'$.launch_state')='started' AND COALESCE(json_extract(data,'$.worker_id'),'')='')))`, space)
}

func CompleteSpaceClaims(tx *sql.Tx, space string) (sql.Result, error) {
	return tx.Exec(`UPDATE collab_claim SET data=json_set(data,'$.state','completed')
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state') NOT IN ('completed','failed')`, space)
}

func DetachSpaceWorkers(tx *sql.Tx, space string) (sql.Result, error) {
	return tx.Exec(`UPDATE collab_worker SET data=json_set(data,'$.state','detached')
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.state')!='detached'`, space)
}

func RejectSpaceSpawns(tx *sql.Tx, space string) (sql.Result, error) {
	return tx.Exec(`UPDATE collab_spawn SET data=json_set(data,'$.state','rejected')
		WHERE json_extract(data,'$.space_id')=? AND json_extract(data,'$.launch_state')='not_started'
		AND json_extract(data,'$.state') IN ('pending','approved')`, space)
}

func UserSpaceLog(tx *sql.Tx, space any, after int64, limit int) ([]wirejson.Object, error) {
	return CollabRows(tx, `SELECT json_object('cursor',e.cursor,'kind',e.kind,'seq',e.seq,'data',json(`+cooperativeDeliveryData+`),
		'stream',e.stream,'worker_launch',json((SELECT json_object('spawn_id',s.id,'session_name',json_extract(s.data,'$.role'),'worker_id',json_extract(s.data,'$.worker_id'))
			FROM collab_claim cl JOIN collab_spawn s ON s.id=json_extract(cl.data,'$.spawn_id')
			WHERE e.kind IN ('started','bound') AND e.stream LIKE 'claim:%'
			AND cl.id=substr(e.stream,7) AND json_extract(cl.data,'$.kind')='spawn'
			AND json_extract(s.data,'$.space_id')=e.space_id
			AND e.seq=(SELECT min(launch.seq) FROM collab_event launch WHERE launch.stream=e.stream AND launch.kind IN ('started','bound')))))
		FROM collab_event AS e WHERE e.space_id=? AND e.cursor>?
		AND COALESCE(json_extract(e.data,'$.router_only'),0)=0
		AND json_extract(e.data,'$.mention_message_id') IS NULL ORDER BY e.cursor LIMIT ?`, space, after, limit)
}

func NoticeSource(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow("SELECT space_id,kind,data FROM collab_event WHERE stream=? AND seq=1", stream)
}

func ConversationQuoteSource(tx *sql.Tx, space string, cursor int64) *sql.Row {
	return tx.QueryRow(`SELECT kind,stream,data FROM collab_event
		WHERE space_id=? AND cursor=? AND COALESCE(json_extract(data,'$.router_only'),0)=0`, space, cursor)
}

func HasEvent(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_event WHERE stream=?)", stream)
}

func DeliveryReceiptSource(tx *sql.Tx, workID any, daemon any, owner any) *sql.Row {
	return tx.QueryRow(`SELECT e.data FROM collab_event e JOIN collab_space s ON s.id=e.space_id
  WHERE json_extract(e.data,'$.work_id')=? AND json_extract(e.data,'$.daemon_id')=?
  AND json_extract(s.data,'$.owner_id')=?
  AND (e.kind IN ('message','reply','steer','result_available','wake','question','worker_joined','worker_removed','worker_message_notice','worker_ready')
    OR (e.kind='cancel' AND json_extract(e.data,'$.target_role')='worker'))
  AND json_extract(e.data,'$.cooperative_worker_id') IS NULL
  AND (e.kind!='question' OR json_extract(e.data,'$.question_epoch') IS NOT NULL)`, workID, daemon, owner)
}

func MessageSpace(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow("SELECT space_id FROM collab_event WHERE stream=? AND seq=1 AND kind='message'", stream)
}

func HasFirstEvent(tx *sql.Tx, stream string) *sql.Row {
	return tx.QueryRow("SELECT EXISTS(SELECT 1 FROM collab_event WHERE stream=? AND seq=1)", stream)
}
