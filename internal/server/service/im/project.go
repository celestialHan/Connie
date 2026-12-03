package im

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

type Projects []model.IMProvider

func (p Projects) provider(id string) model.IMProvider {
	for _, provider := range p {
		if provider.Channel().ID == id {
			return provider
		}
	}
	return nil
}

func availableBot(provider model.IMProvider, id, owner string) bool {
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

func validSenders(v any) bool {
	senders, ok := v.(model.Object)
	if !ok || len(senders) == 0 || len(senders) > 100 {
		return false
	}
	for user, label := range senders {
		if !wirejson.ID(user) || (label != "" && !model.IMText(160)(label)) {
			return false
		}
	}
	return true
}

// Settings reads and updates the binding for a project the caller has authorized.
func (p Projects) Settings(tx *sql.Tx, input *model.CollabInput) (model.Object, error) {
	space, owner := input.Params["space"], wirejson.Str(input.Auth, "subject")
	if input.Route.Method == "POST" {
		if wirejson.Str(input.Body, "provider") == "none" {
			if !wirejson.Shape(input.Body, map[string]wirejson.Rule{"request_id": wirejson.ID, "provider": wirejson.Enum("none")}, nil) {
				return nil, model.Invalid
			}
			if err := dal.DeleteIMBinding(tx, space); err != nil {
				return nil, err
			}
		} else if err := p.saveBinding(tx, input, space, owner); err != nil {
			return nil, err
		}
	}
	var binding any
	var raw string
	err := dal.IMProjectBinding(tx, space).Scan(&raw)
	if err == nil {
		binding, err = dal.CollabObject([]byte(raw))
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	channels, bots := []model.IMChannel{}, []model.Object{}
	for _, provider := range p {
		channel := provider.Channel()
		channels = append(channels, channel)
		for _, bot := range provider.Bots() {
			if bot.Owner == owner {
				bots = append(bots, model.Object{"provider": channel.ID, "id": bot.ID, "display_name": bot.Name})
			}
		}
	}
	return model.Object{"binding": binding, "channels": channels, "bots": bots}, nil
}

func (p Projects) saveBinding(tx *sql.Tx, input *model.CollabInput, space, owner string) error {
	body := input.Body
	if !wirejson.Shape(body, map[string]wirejson.Rule{"request_id": wirejson.ID, "provider": model.IMChannelID, "bot_id": wirejson.ID,
		"chat_id": wirejson.ID, "allowed_senders": validSenders},
		map[string]wirejson.Rule{"chat_name": model.IMText(160), "disable_reactions": wirejson.Boolean}) {
		return model.Invalid
	}
	provider := p.provider(wirejson.Str(body, "provider"))
	if !availableBot(provider, wirejson.Str(body, "bot_id"), owner) {
		return model.Forbidden
	}
	if input.Space["state"] == "finished" {
		return model.Conflict
	}
	data := wirejson.JSONBytes(collab.PublicFields(body, "provider", "bot_id", "chat_id", "chat_name", "allowed_senders", "disable_reactions"))
	binding := model.IMBinding{SpaceID: space, Revision: collab.RandomCollabID()}
	if err := json.Unmarshal(data, &binding); err != nil {
		return model.Invalid
	}
	if err := provider.ValidateBinding(binding); err != nil {
		return model.Invalid
	}
	used, err := dal.IMChatInUse(tx, binding)
	if err != nil {
		return err
	}
	if used {
		return model.Conflict
	}
	return dal.SaveIMBinding(tx, binding, data)
}

func (p Projects) Bindings(ctx context.Context, db *sql.DB, channel string) ([]model.IMBinding, error) {
	provider := p.provider(channel)
	if provider == nil {
		return nil, nil
	}
	candidates, err := dal.IMBindings(ctx, db, channel)
	if err != nil {
		return nil, err
	}
	var bindings []model.IMBinding
	for _, b := range candidates {
		if availableBot(provider, b.BotID, b.Owner) {
			bindings = append(bindings, b.IMBinding)
		}
	}
	return bindings, nil
}

func (p Projects) AuthorizeBinding(tx *sql.Tx, b model.IMBinding) (space, binding model.Object, err error) {
	var raw string
	if err = dal.IMLookupBinding(tx, b).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = model.ErrIMBindingInactive
		}
		return nil, nil, err
	}
	binding, err = dal.CollabObject([]byte(raw))
	if err != nil {
		return nil, nil, err
	}
	space, err = dal.CollabGet(tx, dal.Spaces, b.SpaceID)
	if err != nil {
		return nil, nil, err
	}
	if wirejson.Str(binding, "bot_id") != b.BotID || !availableBot(p.provider(b.Provider), b.BotID, wirejson.Str(space, "owner_id")) {
		return nil, nil, model.ErrIMBindingInactive
	}
	return space, binding, nil
}

func MessageMatchesBinding(body, binding model.Object) bool {
	origin := wirejson.Obj(body, "origin")
	sender := wirejson.Str(origin, "sender_id")
	if sender == "" {
		sender = wirejson.Str(origin, "sender_open_id")
	}
	return origin["channel"] == binding["provider"] && origin["chat_id"] == binding["chat_id"] &&
		wirejson.Has(wirejson.Obj(binding, "allowed_senders"), sender)
}
