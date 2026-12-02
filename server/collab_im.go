package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	"connie/server/internal/im"
)

const spaceIMRoute = "spaces/:space/im"

// RunIM ties the registered providers to the Server's lifetime.
func (s *Server) RunIM(ctx context.Context) {
	var running sync.WaitGroup
	for _, provider := range s.imProviders {
		running.Go(func() { provider.Run(ctx, s) })
	}
	running.Wait()
}

func (s *Server) imProvider(id string) im.Provider {
	for _, provider := range s.imProviders {
		if provider.Channel().ID == id {
			return provider
		}
	}
	return nil
}

func availableIMBot(provider im.Provider, id, owner string) bool {
	if provider == nil {
		return false
	}
	for _, bot := range provider.Bots() {
		if bot.ID == id && bot.Owner == owner {
			return true
		}
	}
	return false
}

func validIMSenders(v any) bool {
	senders, ok := v.(Object)
	if !ok || len(senders) == 0 || len(senders) > 100 {
		return false
	}
	for user, label := range senders {
		if !id(user) || (label != "" && !imText(160)(label)) {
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
		} else if err := c.saveIMBinding(space, owner); err != nil {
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
	channels, bots := []im.Channel{}, []Object{}
	for _, provider := range c.s.imProviders {
		channel := provider.Channel()
		channels = append(channels, channel)
		for _, bot := range provider.Bots() {
			if bot.Owner == owner {
				bots = append(bots, Object{"provider": channel.ID, "id": bot.ID, "display_name": bot.Name})
			}
		}
	}
	return Object{"binding": binding, "channels": channels, "bots": bots}, nil
}

func (c *collabCall) saveIMBinding(space, owner string) error {
	if !shape(c.body, map[string]rule{"request_id": id, "provider": imChannelID, "bot_id": id,
		"chat_id": id, "allowed_senders": validIMSenders},
		map[string]rule{"chat_name": imText(160), "disable_reactions": boolean}) {
		return invalid
	}
	channel, bot, chat := str(c.body, "provider"), str(c.body, "bot_id"), str(c.body, "chat_id")
	provider := c.s.imProvider(channel)
	if !availableIMBot(provider, bot, owner) {
		return forbidden
	}
	if c.space["state"] == "finished" {
		return conflict
	}
	data := jsonBytes(publicFields(c.body, "provider", "bot_id", "chat_id", "chat_name", "allowed_senders", "disable_reactions"))
	binding := im.Binding{SpaceID: space}
	if err := json.Unmarshal(data, &binding); err != nil {
		return invalid
	}
	if err := provider.ValidateBinding(binding); err != nil {
		return invalid
	}
	var used bool
	if err := c.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM collab_space_im WHERE provider=? AND bot_id=? AND chat_id=? AND space_id!=?)`,
		channel, bot, chat, space).Scan(&used); err != nil {
		return err
	}
	if used {
		return conflict
	}
	_, err := c.tx.Exec(`INSERT INTO collab_space_im(space_id,provider,bot_id,chat_id,revision,data) VALUES(?,?,?,?,?,?)
 ON CONFLICT(space_id) DO UPDATE SET provider=excluded.provider,bot_id=excluded.bot_id,chat_id=excluded.chat_id,
 revision=excluded.revision,data=excluded.data WHERE collab_space_im.data!=excluded.data`, space, channel, bot, chat, randomCollabID(), string(data))
	return err
}

// IMBindings returns current bindings whose bot is still registered to the
// same owner. The revision fences connector work after a settings change.
func (s *Server) IMBindings(ctx context.Context, channel string) ([]im.Binding, error) {
	provider := s.imProvider(channel)
	if provider == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT im.space_id,im.revision,im.data,json_extract(sp.data,'$.owner_id')
 FROM collab_space_im im JOIN collab_space sp ON sp.id=im.space_id WHERE im.provider=? AND json_extract(sp.data,'$.deleted_at') IS NULL`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []im.Binding
	for rows.Next() {
		var b im.Binding
		var raw, owner string
		if err := rows.Scan(&b.SpaceID, &b.Revision, &raw, &owner); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &b); err != nil {
			return nil, err
		}
		if availableIMBot(provider, b.BotID, owner) {
			bindings = append(bindings, b)
		}
	}
	return bindings, rows.Err()
}

func (s *Server) IMBindingActive(ctx context.Context, b im.Binding) (bool, error) {
	var active bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM collab_space_im WHERE space_id=? AND provider=? AND revision=?)`,
		b.SpaceID, b.Provider, b.Revision).Scan(&active)
	return active, err
}

func (s *Server) imCall(ctx context.Context, b im.Binding, use func(*collabCall, Object) error) error {
	return s.transact(ctx, func(tx *sql.Tx) error {
		var revision, raw string
		err := tx.QueryRow(`SELECT revision,data FROM collab_space_im WHERE space_id=? AND provider=?`, b.SpaceID, b.Provider).Scan(&revision, &raw)
		if errors.Is(err, sql.ErrNoRows) || err == nil && b.Revision != revision {
			return im.ErrBindingInactive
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
		if str(binding, "bot_id") != b.BotID || !availableIMBot(s.imProvider(b.Provider), b.BotID, owner) {
			return im.ErrBindingInactive
		}
		return use(&collabCall{s: s, tx: tx, space: space, now: s.now().UnixMilli(), p: map[string]string{"space": b.SpaceID},
			auth: Object{"role": "user", "subject": owner}}, binding)
	})
}

// SubmitIMMessage uses the same idempotent user-message operation as PMO.
func (s *Server) SubmitIMMessage(ctx context.Context, b im.Binding, raw json.RawMessage) (string, error) {
	body, err := collabObject(raw)
	if err != nil || len(raw) > maxEnvelope {
		return "", im.ErrMessageRejected
	}
	var messageID string
	err = s.imCall(ctx, b, func(c *collabCall, binding Object) error {
		origin := obj(body, "origin")
		sender := str(origin, "sender_id")
		if sender == "" {
			sender = str(origin, "sender_open_id")
		}
		if str(origin, "channel") != b.Provider || !has(obj(binding, "allowed_senders"), sender) || origin["chat_id"] != binding["chat_id"] {
			return im.ErrMessageRejected
		}
		c.body, c.route = body, collabRoute{method: "POST", path: "spaces/:space/messages", status: 202}
		result, err := c.execute()
		messageID = str(result, "message_id")
		return err
	})
	if errors.Is(err, invalid) || errors.Is(err, conflict) || errors.Is(err, tooLarge) {
		return "", im.ErrMessageRejected
	}
	return messageID, err
}

func (s *Server) IMReplyLog(ctx context.Context, b im.Binding, after int64, limit int) ([]im.Event, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, invalid
	}
	var result Object
	err := s.imCall(ctx, b, func(c *collabCall, _ Object) error {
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
	var events []im.Event
	err = json.Unmarshal(jsonBytes(result["items"]), &events)
	return events, err
}
