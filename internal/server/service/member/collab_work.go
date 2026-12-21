package member

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type eventPosition struct {
	After, Position, Upper int64
	Claim                  string
	Claims                 bool
	Item                   int64
	Offset                 int
}

func (c *request) eventCursor(pos eventPosition) string {
	raw := base64.RawURLEncoding.EncodeToString(protocol.JSONBytes(pos))
	return raw + "." + policy.CollabSecret(c.Secret, c.Epoch, "work-page", raw)
}

func (c *request) readEventCursor(cursor string) (eventPosition, error) {
	var pos eventPosition
	raw, signature, ok := strings.Cut(cursor, ".")
	if ok && hmac.Equal([]byte(signature), []byte(policy.CollabSecret(c.Secret, c.Epoch, "work-page", raw))) {
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err == nil && json.Unmarshal(data, &pos) == nil {
			return pos, nil
		}
	}
	return pos, model.NotReady
}

func (c *request) projectEvent(item model.Object) (model.Object, error) {
	space, err := dal.CollabGet(c.Tx, dal.Spaces, jsonx.Str(item, "space_id"))
	if err == model.NotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !policy.Narrower(jsonx.Obj(space, "scope"), jsonx.Obj(c.Auth, "scope")) {
		return nil, nil
	}
	if item["kind"] == "project_finished" {
		claim, err := c.Dependencies.LatestRouterClaim(jsonx.Str(space, "space_id"))
		if err != nil {
			return nil, err
		}
		if space["state"] != "finished" || claim == nil || claim["state"] != "completed" || !c.ControlsClaim(claim) ||
			claim["claim_id"] != item["claim_id"] || claim["session_id"] != item["session_id"] {
			return nil, nil
		}
	}
	if jsonx.Has(item, "cooperative_worker_id") {
		return c.inboxNotice(item)
	}
	if jsonx.Str(item, "kind") == "task" {
		var revoked bool
		if err := dal.HasRevokedWorkerTask(c.Tx, jsonx.Str(jsonx.Obj(item, "task"), "task_id")).Scan(&revoked); err != nil || revoked {
			return nil, err
		}
	}
	if jsonx.Str(item, "kind") == "spawn" {
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, jsonx.Str(item, "spawn_id"))
		if err != nil {
			return nil, err
		}
		if jsonx.Str(sp, "state") != "approved" || jsonx.Num(sp, "expires_at") <= c.Now || jsonx.Str(sp, "launch_state") != "not_started" ||
			!policy.Within(jsonx.Str(sp, "cwd"), jsonx.Obj(c.Auth, "scope")) {
			return nil, nil
		}
		item["approval_ticket"] = c.ticket(sp)
	}
	return item, nil
}

// Only the registered controller may learn that an inbox changed. Reading
// its contents and claiming a task still require the member credential.
func (c *request) inboxNotice(item model.Object) (model.Object, error) {
	id := jsonx.Str(item, "cooperative_worker_id")
	worker, err := dal.CollabGet(c.Tx, dal.Workers, id)
	if err == model.NotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if id == "" || jsonx.Num(item, "membership_epoch") < 1 || item["inbox_worker_id"] != id || worker["space_id"] != item["space_id"] ||
		worker["daemon_id"] != c.Auth["daemon_id"] || worker["registration_grant"] != policy.CollabDigest([]byte(c.Secret)) ||
		worker["attach_mode"] != collab.Cooperative || !jsonx.Enum("attached", "detaching")(worker["state"]) ||
		jsonx.Num(worker, "membership_epoch") != jsonx.Num(item, "membership_epoch") {
		return nil, nil
	}
	notice := policy.PublicFields(item, "daemon_id", "space_id", "inbox_worker_id", "membership_epoch", "cursor")
	notice["kind"] = "cooperative_inbox"
	notice["work_id"] = "inbox_" + strconv.FormatInt(jsonx.Num(item, "cursor"), 10)
	return notice, nil
}

// Events preserves the paginated /work contract for recovery and older clients.
func (c *request) Events() (model.Object, error) {
	return c.eventPage(false)
}

// Pushes use the same projection as HTTP. Only an HTTP scan can establish
// a complete claim snapshot or continue an oversized page.
func (c *request) PushEvents() (model.Object, error) {
	return c.eventPage(true)
}

func (c *request) eventPage(push bool) (model.Object, error) {
	pos := eventPosition{After: c.After}
	var err error
	if c.EventPage != "" {
		pos, err = c.readEventCursor(c.EventPage)
	} else {
		err = dal.EventWaterline(c.Tx, c.Auth["daemon_id"], c.Auth["owner_id"]).Scan(&pos.Upper)
		pos.Upper = max(pos.Upper, pos.After)
	}
	if err != nil {
		return nil, err
	}
	if pos.Item != 0 || pos.Claim != "" && !pos.Claims {
		return c.eventChunk(pos)
	}
	limit := c.EventLimit
	if limit == 0 {
		limit = 50
	}
	items, active := []model.Object{}, []model.Object{}
	// Reserve room for envelope fields and the continuation cursor.
	budget := collab.CollabPageBytes - 4096
	more := false
	if !pos.Claims {
		rows, err := dal.EventCandidates(c.Tx, pos.Position, pos.After, pos.Upper, pos.Position, pos.Upper, pos.After, c.Now, pos.Position, pos.Upper, c.Auth["daemon_id"], c.Auth["owner_id"], limit+1)
		if err != nil {
			return nil, err
		}
		for i, row := range rows {
			if i == limit {
				more = true
				break
			}
			position := jsonx.Num(row, "cursor")
			item, err := c.eventAt(position)
			if err != nil {
				return nil, err
			}
			if item != nil {
				size := len(protocol.JSONBytes(item)) + 1
				if size > collab.CollabPageBytes-4096 {
					if push {
						more = true
						break
					}
					item = model.Object{"work_id": item["work_id"], "detail_cursor": c.eventCursor(eventPosition{Item: position})}
					size = len(protocol.JSONBytes(item)) + 1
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
	if push {
		if !more && len(items) == 0 && pos.After == pos.Upper {
			return nil, nil
		}
		batch := model.Object{"after": pos.After, "checkpoint_after": pos.Upper, "server_epoch": c.Epoch, "items": items}
		if more {
			batch["resync"] = true
		}
		return batch, nil
	}
	if pos.Claims {
		rows, err := dal.EventClaims(c.Tx, pos.Claim, c.Auth["daemon_id"], c.Auth["owner_id"], limit+1)
		if err != nil {
			return nil, err
		}
		for i, cl := range rows {
			if i == limit {
				more = true
				break
			}
			key := jsonx.Str(cl, "claim_id")
			if c.ControlsClaim(cl) && policy.Narrower(jsonx.Obj(cl, "scope"), jsonx.Obj(c.Auth, "scope")) {
				claimProjection(cl)
				size := len(protocol.JSONBytes(cl)) + 1
				if size > collab.CollabPageBytes-4096 {
					cl = model.Object{"claim_id": key, "detail_cursor": c.eventCursor(eventPosition{Claim: key})}
					size = len(protocol.JSONBytes(cl)) + 1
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
		next = c.eventCursor(pos)
	} else {
		checkpoint = pos.Upper
	}
	return model.Object{"items": items, "claims": active, "cooperative_notices": true, "next_cursor": checkpoint, "checkpoint_after": checkpoint,
		"next_page_cursor": next, "has_more": more, "scan_complete": !more, "server_epoch": c.Epoch}, nil
}

func (c *request) eventAt(cursor int64) (model.Object, error) {
	var raw []byte
	err := dal.EventDelivery(c.Tx, cursor, c.Auth["daemon_id"], c.Auth["owner_id"]).Scan(&raw)
	if err != nil {
		return nil, err
	}
	item, err := dal.CollabObject(raw)
	if err != nil {
		return nil, err
	}
	return c.projectEvent(item)
}

func claimProjection(cl model.Object) model.Object {
	if cl["rewake_required"] == true {
		cl["requires_rewake"] = true
	}
	work := jsonx.Obj(cl, "work")
	cl["work"] = model.Object{"cwd": work["cwd"], "task": policy.PublicFields(jsonx.Obj(work, "task"), "worker_id")}
	return policy.PublicClaim(cl)
}

func (c *request) eventChunk(pos eventPosition) (model.Object, error) {
	var item model.Object
	if pos.Item != 0 {
		var err error
		item, err = c.eventAt(pos.Item)
		if err != nil {
			return nil, err
		}
		if item == nil {
			return nil, model.NotReady
		}
	} else {
		cl, err := dal.CollabGet(c.Tx, dal.Claims, pos.Claim)
		if err != nil {
			return nil, err
		}
		if !c.ControlsClaim(cl) || !policy.Narrower(jsonx.Obj(cl, "scope"), jsonx.Obj(c.Auth, "scope")) {
			return nil, model.Forbidden
		}
		if _, err := dal.CollabGet(c.Tx, dal.Spaces, jsonx.Str(cl, "space_id")); err != nil {
			return nil, err
		}
		item = claimProjection(cl)
	}
	raw := protocol.JSONBytes(item)
	if pos.Offset >= len(raw) {
		return nil, model.NotReady
	}
	offset := pos.Offset
	end := min(pos.Offset+collab.CollabChunkBytes, len(raw))
	var next any
	if end < len(raw) {
		pos.Offset = end
		next = c.eventCursor(pos)
	}
	return model.Object{"chunk": base64.StdEncoding.EncodeToString(raw[offset:end]), "next_page_cursor": next,
		"server_epoch": c.Epoch, "digest": policy.CollabDigest(raw), "length": len(raw)}, nil
}
