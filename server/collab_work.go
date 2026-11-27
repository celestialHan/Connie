package server

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"strings"
)

const collabPageBytes = 256 * 1024
const collabChunkBytes = 96 * 1024

type collabWorkPosition struct {
	After, Position, Upper int64
	Claim                  string
	Claims                 bool
	Item                   int64
	Offset                 int
}

func (c *collabCall) workCursor(pos collabWorkPosition) string {
	raw := base64.RawURLEncoding.EncodeToString(jsonBytes(pos))
	return raw + "." + collabSecret(c.secret, c.s.serverEpoch, "work-page", raw)
}

func (c *collabCall) readWorkCursor(cursor string) (collabWorkPosition, error) {
	var pos collabWorkPosition
	raw, signature, ok := strings.Cut(cursor, ".")
	if ok && hmac.Equal([]byte(signature), []byte(collabSecret(c.secret, c.s.serverEpoch, "work-page", raw))) {
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err == nil && json.Unmarshal(data, &pos) == nil {
			return pos, nil
		}
	}
	return pos, notReady
}

func (c *collabCall) eligibleWork(item Object) (bool, error) {
	space, err := collabGet(c.tx, spaces, str(item, "space_id"))
	if err != nil {
		return false, err
	}
	if !narrower(obj(space, "scope"), obj(c.auth, "scope")) {
		return false, nil
	}
	if str(item, "target_role") == "worker" && str(item, "worker_id") != "" {
		w, err := collabGet(c.tx, workers, str(item, "worker_id"))
		if err != nil && err != notFound {
			return false, err
		}
		if str(w, "attach_mode") == "cooperative" {
			return false, nil
		}
	}
	if str(item, "kind") == "spawn" {
		sp, err := collabGet(c.tx, spawns, str(item, "spawn_id"))
		if err != nil {
			return false, err
		}
		if str(sp, "state") != "approved" || num(sp, "expires_at") <= c.now || str(sp, "launch_state") != "not_started" ||
			!within(str(sp, "cwd"), obj(c.auth, "scope")) {
			return false, nil
		}
		item["approval_ticket"] = c.ticket(sp)
	}
	return true, nil
}

func (c *collabCall) work() (Object, error) {
	pos := collabWorkPosition{After: c.after}
	var err error
	if c.workPage != "" {
		pos, err = c.readWorkCursor(c.workPage)
	} else {
		err = c.tx.QueryRow(`SELECT COALESCE(MAX(e.cursor),0) FROM collab_event e JOIN collab_space s ON s.id=e.space_id
    WHERE json_extract(e.data,'$.daemon_id')=? AND json_extract(s.data,'$.owner_id')=?`,
			c.auth["daemon_id"], c.auth["owner_id"]).Scan(&pos.Upper)
		pos.Upper = max(pos.Upper, pos.After)
	}
	if err != nil {
		return nil, err
	}
	if pos.Item != 0 || pos.Claim != "" && !pos.Claims {
		return c.workChunk(pos)
	}
	limit := c.workLimit
	if limit == 0 {
		limit = 50
	}
	items, active := []Object{}, []Object{}
	// Reserve room for envelope fields and the continuation cursor.
	budget := collabPageBytes - 4096
	more := false
	if !pos.Claims {
		rows, err := collabRows(c.tx, `WITH candidates AS (
			SELECT cursor, space_id, data FROM collab_event
			WHERE cursor>max(?,?) AND cursor<=? AND kind NOT IN ('spawn','cooperative_task','cooperative_cancel')
			UNION ALL
			SELECT e.cursor, e.space_id, e.data FROM collab_event e
			WHERE e.cursor>? AND e.cursor<=min(?,?) AND e.kind IN ('task','wake')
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
		ORDER BY e.cursor LIMIT ?`, pos.Position, pos.After, pos.Upper, pos.Position, pos.Upper, pos.After,
			c.now, pos.Position, pos.Upper, c.auth["daemon_id"], c.auth["owner_id"], limit+1)
		if err != nil {
			return nil, err
		}
		for i, row := range rows {
			if i == limit {
				more = true
				break
			}
			position := num(row, "cursor")
			item, err := c.workAt(position)
			if err != nil {
				return nil, err
			}
			eligible, err := c.eligibleWork(item)
			if err != nil {
				return nil, err
			}
			if eligible {
				size := len(jsonBytes(item)) + 1
				if size > collabPageBytes-4096 {
					item = Object{"work_id": item["work_id"], "detail_cursor": c.workCursor(collabWorkPosition{Item: position})}
					size = len(jsonBytes(item)) + 1
				}
				if size > budget {
					more = true
					break
				}
				budget -= size
				items = append(items, item)
			}
			pos.Position = position
		}
		pos.Claims = !more
	}
	if pos.Claims {
		rows, err := collabRows(c.tx, `SELECT cl.data FROM collab_claim cl
    JOIN collab_space s ON s.id=json_extract(cl.data,'$.space_id')
    WHERE cl.id>? AND json_extract(cl.data,'$.daemon_id')=? AND json_extract(s.data,'$.owner_id')=?
    AND COALESCE(json_extract(cl.data,'$.attach_mode'),'')!='cooperative'
    AND json_extract(cl.data,'$.state') NOT IN ('completed','failed') ORDER BY cl.id LIMIT ?`,
			pos.Claim, c.auth["daemon_id"], c.auth["owner_id"], limit+1)
		if err != nil {
			return nil, err
		}
		for i, cl := range rows {
			if i == limit {
				more = true
				break
			}
			key := str(cl, "claim_id")
			if c.controlsClaim(cl) && narrower(obj(cl, "scope"), obj(c.auth, "scope")) {
				workClaimProjection(cl)
				size := len(jsonBytes(cl)) + 1
				if size > collabPageBytes-4096 {
					cl = Object{"claim_id": key, "detail_cursor": c.workCursor(collabWorkPosition{Claim: key})}
					size = len(jsonBytes(cl)) + 1
				}
				if size > budget {
					more = true
					break
				}
				budget -= size
				active = append(active, cl)
			}
			pos.Claim = key
		}
	}
	checkpoint := pos.After
	var next any
	if more {
		next = c.workCursor(pos)
	} else {
		checkpoint = pos.Upper
	}
	return Object{"items": items, "claims": active, "next_cursor": checkpoint, "checkpoint_after": checkpoint,
		"next_page_cursor": next, "has_more": more, "scan_complete": !more, "server_epoch": c.s.serverEpoch}, nil
}

func (c *collabCall) workAt(cursor int64) (Object, error) {
	var raw []byte
	err := c.tx.QueryRow(`SELECT json_set(e.data,'$.cursor',e.cursor) FROM collab_event e
		JOIN collab_space s ON s.id=e.space_id WHERE e.cursor=? AND
		json_extract(e.data,'$.daemon_id')=? AND json_extract(s.data,'$.owner_id')=?`,
		cursor, c.auth["daemon_id"], c.auth["owner_id"]).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return collabObject(raw)
}

func workClaimProjection(cl Object) Object {
	if cl["rewake_required"] == true {
		cl["requires_rewake"] = true
	}
	work := obj(cl, "work")
	cl["work"] = Object{"cwd": work["cwd"], "task": publicFields(obj(work, "task"), "worker_id")}
	return publicClaim(cl)
}

func (c *collabCall) workChunk(pos collabWorkPosition) (Object, error) {
	var item Object
	if pos.Item != 0 {
		var err error
		item, err = c.workAt(pos.Item)
		if err != nil {
			return nil, err
		}
		eligible, err := c.eligibleWork(item)
		if err != nil {
			return nil, err
		}
		if !eligible {
			return nil, notReady
		}
	} else {
		cl, err := collabGet(c.tx, claims, pos.Claim)
		if err != nil {
			return nil, err
		}
		if !c.controlsClaim(cl) || !narrower(obj(cl, "scope"), obj(c.auth, "scope")) {
			return nil, forbidden
		}
		item = workClaimProjection(cl)
	}
	raw := jsonBytes(item)
	if pos.Offset >= len(raw) {
		return nil, notReady
	}
	offset := pos.Offset
	end := min(pos.Offset+collabChunkBytes, len(raw))
	var next any
	if end < len(raw) {
		pos.Offset = end
		next = c.workCursor(pos)
	}
	return Object{"chunk": base64.StdEncoding.EncodeToString(raw[offset:end]), "next_page_cursor": next,
		"server_epoch": c.s.serverEpoch, "digest": collabDigest(raw), "length": len(raw)}, nil
}
