package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const spaceIMRoute = "spaces/:space/im"

// FeishuBot is a catalog entry for a Server-owned bot. App credentials live
// with the connector and are never part of a project setting.
type FeishuBot struct {
	ID, Name, Owner string
}

type FeishuBinding struct {
	SpaceID          string            `json:"-"`
	Revision         string            `json:"-"`
	Provider         string            `json:"provider"`
	BotID            string            `json:"bot_id"`
	ChatID           string            `json:"chat_id"`
	ChatName         string            `json:"chat_name,omitempty"`
	AllowedSenders   map[string]string `json:"allowed_senders"`
	DisableReactions bool              `json:"disable_reactions,omitempty"`
}

var (
	ErrFeishuBindingInactive = errors.New("Feishu project binding is inactive")
	ErrFeishuMessageRejected = errors.New("Feishu message was rejected")
)

func (s *Server) feishuBot(id, owner string) bool {
	for _, bot := range s.feishuBots {
		if bot.ID == id && bot.Owner == owner {
			return true
		}
	}
	return false
}

func validFeishuSenders(v any) bool {
	senders, ok := v.(Object)
	if !ok || len(senders) == 0 || len(senders) > 100 {
		return false
	}
	for user, label := range senders {
		if !feishuOriginID("ou_")(user) || (label != "" && !feishuOriginText(160)(label)) {
			return false
		}
	}
	return true
}

func (c *collabCall) spaceIM() (Object, error) {
	space, owner := c.p["space"], str(c.auth, "subject")
	if c.route.method == "POST" {
		if str(c.body, "provider") == "none" {
			if !shape(c.body, map[string]rule{"request_id": id, "provider": enum("none")}, nil) {
				return nil, invalid
			}
			if _, err := c.tx.Exec(`DELETE FROM collab_space_im WHERE space_id=?`, space); err != nil {
				return nil, err
			}
		} else if err := c.saveFeishuBinding(space, owner); err != nil {
			return nil, err
		}
	}
	var binding any
	var raw string
	err := c.tx.QueryRow(`SELECT data FROM collab_space_im WHERE space_id=?`, space).Scan(&raw)
	if err == nil {
		binding, err = collabObject([]byte(raw))
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	bots := []Object{}
	for _, bot := range c.s.feishuBots {
		if bot.Owner == owner {
			bots = append(bots, Object{"id": bot.ID, "display_name": bot.Name})
		}
	}
	return Object{"binding": binding, "bots": bots}, nil
}

func (c *collabCall) saveFeishuBinding(space, owner string) error {
	if !shape(c.body, map[string]rule{"request_id": id, "provider": enum("feishu"), "bot_id": feishuOriginID("cli_"),
		"chat_id": feishuOriginID("oc_"), "allowed_senders": validFeishuSenders},
		map[string]rule{"chat_name": feishuOriginText(160), "disable_reactions": boolean}) {
		return invalid
	}
	bot, chat := str(c.body, "bot_id"), str(c.body, "chat_id")
	if !c.s.feishuBot(bot, owner) {
		return forbidden
	}
	if c.space["state"] == "finished" {
		return conflict
	}
	var used bool
	if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_space_im WHERE bot_id=? AND chat_id=? AND space_id!=?)`, bot, chat, space).Scan(&used); err != nil {
		return err
	}
	if used {
		return conflict
	}
	data := publicFields(c.body, "provider", "bot_id", "chat_id", "chat_name", "allowed_senders", "disable_reactions")
	_, err := c.tx.Exec(`INSERT INTO collab_space_im(space_id,bot_id,chat_id,revision,data) VALUES(?,?,?,?,?)
 ON CONFLICT(space_id) DO UPDATE SET bot_id=excluded.bot_id,chat_id=excluded.chat_id,revision=excluded.revision,data=excluded.data
 WHERE collab_space_im.data!=excluded.data`, space, bot, chat, randomCollabID(), string(jsonBytes(data)))
	return err
}

// FeishuBindings returns current bindings whose bot is still registered to the
// same owner. The revision fences connector work after a settings change.
func (s *Server) FeishuBindings(ctx context.Context) ([]FeishuBinding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT im.space_id,im.revision,im.data,json_extract(sp.data,'$.owner_id')
 FROM collab_space_im im JOIN collab_space sp ON sp.id=im.space_id WHERE json_extract(sp.data,'$.deleted_at') IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []FeishuBinding
	for rows.Next() {
		var b FeishuBinding
		var raw, owner string
		if err := rows.Scan(&b.SpaceID, &b.Revision, &raw, &owner); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &b); err != nil {
			return nil, err
		}
		if s.feishuBot(b.BotID, owner) {
			bindings = append(bindings, b)
		}
	}
	return bindings, rows.Err()
}

func (s *Server) FeishuBindingActive(ctx context.Context, b FeishuBinding) (bool, error) {
	var active bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collab_space_im WHERE space_id=? AND revision=?)`,
		b.SpaceID, b.Revision).Scan(&active)
	return active, err
}

func (s *Server) feishuCall(ctx context.Context, b FeishuBinding, use func(*collabCall, Object) error) error {
	return s.transact(ctx, func(tx *sql.Tx) error {
		var revision, raw string
		err := tx.QueryRow(`SELECT revision,data FROM collab_space_im WHERE space_id=?`, b.SpaceID).Scan(&revision, &raw)
		if errors.Is(err, sql.ErrNoRows) || err == nil && b.Revision != revision {
			return ErrFeishuBindingInactive
		}
		if err != nil {
			return err
		}
		binding, err := collabObject([]byte(raw))
		if err != nil {
			return err
		}
		space, err := collabGet(tx, spaces, b.SpaceID)
		if err != nil {
			return err
		}
		owner := str(space, "owner_id")
		if str(binding, "bot_id") != b.BotID || !s.feishuBot(b.BotID, owner) {
			return ErrFeishuBindingInactive
		}
		return use(&collabCall{s: s, tx: tx, space: space, now: s.now().UnixMilli(), p: map[string]string{"space": b.SpaceID},
			auth: Object{"role": "user", "subject": owner}}, binding)
	})
}

// SubmitFeishuMessage uses the same idempotent user-message operation as PMO.
func (s *Server) SubmitFeishuMessage(ctx context.Context, b FeishuBinding, raw json.RawMessage) (string, error) {
	body, err := collabObject(raw)
	if err != nil || len(raw) > maxEnvelope {
		return "", ErrFeishuMessageRejected
	}
	var messageID string
	err = s.feishuCall(ctx, b, func(c *collabCall, binding Object) error {
		origin := obj(body, "origin")
		if !has(obj(binding, "allowed_senders"), str(origin, "sender_open_id")) || origin["chat_id"] != binding["chat_id"] {
			return ErrFeishuMessageRejected
		}
		c.body, c.route = body, collabRoute{method: "POST", path: "spaces/:space/messages", status: 202}
		result, err := c.execute()
		messageID = str(result, "message_id")
		return err
	})
	if errors.Is(err, invalid) || errors.Is(err, conflict) || errors.Is(err, tooLarge) {
		return "", ErrFeishuMessageRejected
	}
	return messageID, err
}

func (s *Server) FeishuReplyLog(ctx context.Context, b FeishuBinding, after int64, limit int) (json.RawMessage, error) {
	var result Object
	err := s.feishuCall(ctx, b, func(c *collabCall, _ Object) error {
		c.after, c.logLimit = after, limit
		var err error
		result, err = c.userLog()
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := (&collabCall{s: s}).redactUserResponse(ctx, result); err != nil {
		return nil, err
	}
	return jsonBytes(result), nil
}
