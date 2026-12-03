package member

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"strings"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type collabWorkPosition struct {
	After, Position, Upper int64
	Claim                  string
	Claims                 bool
	Item                   int64
	Offset                 int
}

func (c *Request) WorkCursor(pos collabWorkPosition) string {
	raw := base64.RawURLEncoding.EncodeToString(wirejson.JSONBytes(pos))
	return raw + "." + collab.CollabSecret(c.Secret, c.Epoch, "work-page", raw)
}

func (c *Request) ReadWorkCursor(cursor string) (collabWorkPosition, error) {
	var pos collabWorkPosition
	raw, signature, ok := strings.Cut(cursor, ".")
	if ok && hmac.Equal([]byte(signature), []byte(collab.CollabSecret(c.Secret, c.Epoch, "work-page", raw))) {
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err == nil && json.Unmarshal(data, &pos) == nil {
			return pos, nil
		}
	}
	return pos, model.NotReady
}

func (c *Request) EligibleWork(item model.Object) (bool, error) {
	if wirejson.Has(item, "cooperative_worker_id") {
		return false, nil
	}
	space, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(item, "space_id"))
	if err == model.NotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !collab.Narrower(wirejson.Obj(space, "scope"), wirejson.Obj(c.Auth, "scope")) {
		return false, nil
	}
	if wirejson.Str(item, "kind") == "task" {
		var revoked bool
		if err := dal.HasRevokedWorkerTask(c.Tx, wirejson.Str(wirejson.Obj(item, "task"), "task_id")).Scan(&revoked); err != nil || revoked {
			return false, err
		}
	}
	if wirejson.Str(item, "kind") == "spawn" {
		sp, err := dal.CollabGet(c.Tx, dal.Spawns, wirejson.Str(item, "spawn_id"))
		if err != nil {
			return false, err
		}
		if wirejson.Str(sp, "state") != "approved" || wirejson.Num(sp, "expires_at") <= c.Now || wirejson.Str(sp, "launch_state") != "not_started" ||
			!collab.Within(wirejson.Str(sp, "cwd"), wirejson.Obj(c.Auth, "scope")) {
			return false, nil
		}
		item["approval_ticket"] = c.Ticket(sp)
	}
	return true, nil
}

func (c *Request) Work() (model.Object, error) {
	pos := collabWorkPosition{After: c.After}
	var err error
	if c.WorkPage != "" {
		pos, err = c.ReadWorkCursor(c.WorkPage)
	} else {
		err = dal.WorkWaterline(c.Tx, c.Auth["daemon_id"], c.Auth["owner_id"]).Scan(&pos.Upper)
		pos.Upper = max(pos.Upper, pos.After)
	}
	if err != nil {
		return nil, err
	}
	if pos.Item != 0 || pos.Claim != "" && !pos.Claims {
		return c.WorkChunk(pos)
	}
	limit := c.WorkLimit
	if limit == 0 {
		limit = 50
	}
	items, active := []model.Object{}, []model.Object{}
	// Reserve room for envelope fields and the continuation cursor.
	budget := collab.CollabPageBytes - 4096
	more := false
	if !pos.Claims {
		rows, err := dal.WorkCandidates(c.Tx, pos.Position, pos.After, pos.Upper, pos.Position, pos.Upper, pos.After, c.Now, pos.Position, pos.Upper, c.Auth["daemon_id"], c.Auth["owner_id"], limit+1)
		if err != nil {
			return nil, err
		}
		for i, row := range rows {
			if i == limit {
				more = true
				break
			}
			position := wirejson.Num(row, "cursor")
			item, err := c.WorkAt(position)
			if err != nil {
				return nil, err
			}
			eligible, err := c.EligibleWork(item)
			if err != nil {
				return nil, err
			}
			if eligible {
				size := len(wirejson.JSONBytes(item)) + 1
				if size > collab.CollabPageBytes-4096 {
					item = model.Object{"work_id": item["work_id"], "detail_cursor": c.WorkCursor(collabWorkPosition{Item: position})}
					size = len(wirejson.JSONBytes(item)) + 1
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
		rows, err := dal.WorkClaims(c.Tx, pos.Claim, c.Auth["daemon_id"], c.Auth["owner_id"], limit+1)
		if err != nil {
			return nil, err
		}
		for i, cl := range rows {
			if i == limit {
				more = true
				break
			}
			key := wirejson.Str(cl, "claim_id")
			if c.ControlsClaim(cl) && collab.Narrower(wirejson.Obj(cl, "scope"), wirejson.Obj(c.Auth, "scope")) {
				workClaimProjection(cl)
				size := len(wirejson.JSONBytes(cl)) + 1
				if size > collab.CollabPageBytes-4096 {
					cl = model.Object{"claim_id": key, "detail_cursor": c.WorkCursor(collabWorkPosition{Claim: key})}
					size = len(wirejson.JSONBytes(cl)) + 1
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
		next = c.WorkCursor(pos)
	} else {
		checkpoint = pos.Upper
	}
	return model.Object{"items": items, "claims": active, "next_cursor": checkpoint, "checkpoint_after": checkpoint,
		"next_page_cursor": next, "has_more": more, "scan_complete": !more, "server_epoch": c.Epoch}, nil
}

func (c *Request) WorkAt(cursor int64) (model.Object, error) {
	var raw []byte
	err := dal.WorkDelivery(c.Tx, cursor, c.Auth["daemon_id"], c.Auth["owner_id"]).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return dal.CollabObject(raw)
}

func workClaimProjection(cl model.Object) model.Object {
	if cl["rewake_required"] == true {
		cl["requires_rewake"] = true
	}
	work := wirejson.Obj(cl, "work")
	cl["work"] = model.Object{"cwd": work["cwd"], "task": collab.PublicFields(wirejson.Obj(work, "task"), "worker_id")}
	return collab.PublicClaim(cl)
}

func (c *Request) WorkChunk(pos collabWorkPosition) (model.Object, error) {
	var item model.Object
	if pos.Item != 0 {
		var err error
		item, err = c.WorkAt(pos.Item)
		if err != nil {
			return nil, err
		}
		eligible, err := c.EligibleWork(item)
		if err != nil {
			return nil, err
		}
		if !eligible {
			return nil, model.NotReady
		}
	} else {
		cl, err := dal.CollabGet(c.Tx, dal.Claims, pos.Claim)
		if err != nil {
			return nil, err
		}
		if !c.ControlsClaim(cl) || !collab.Narrower(wirejson.Obj(cl, "scope"), wirejson.Obj(c.Auth, "scope")) {
			return nil, model.Forbidden
		}
		if _, err := dal.CollabGet(c.Tx, dal.Spaces, wirejson.Str(cl, "space_id")); err != nil {
			return nil, err
		}
		item = workClaimProjection(cl)
	}
	raw := wirejson.JSONBytes(item)
	if pos.Offset >= len(raw) {
		return nil, model.NotReady
	}
	offset := pos.Offset
	end := min(pos.Offset+collab.CollabChunkBytes, len(raw))
	var next any
	if end < len(raw) {
		pos.Offset = end
		next = c.WorkCursor(pos)
	}
	return model.Object{"chunk": base64.StdEncoding.EncodeToString(raw[offset:end]), "next_page_cursor": next,
		"server_epoch": c.Epoch, "digest": collab.CollabDigest(raw), "length": len(raw)}, nil
}
