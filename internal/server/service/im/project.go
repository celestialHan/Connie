package im

import (
	"context"
	"encoding/json"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

var policy = collab.New()

type projects []model.IMProvider

func (p projects) provider(id string) model.IMProvider {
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
		if !protocol.ValidID(user) || (label != "" && !model.IMText(160)(label)) {
			return false
		}
	}
	return true
}

func (p projects) UpdateSettings(tx *dal.Transaction, input *model.CollabInput) (model.Object, error) {
	space, owner := input.Params["space"], jsonx.Str(input.Auth, "subject")
	if jsonx.Str(input.Body, "provider") == "none" {
		if !jsonx.Shape(input.Body, map[string]jsonx.Rule{"request_id": protocol.ValidID, "provider": jsonx.Enum("none")}, nil) {
			return nil, model.Invalid
		}
		if err := dal.DeleteIMBinding(tx, space); err != nil {
			return nil, err
		}
	} else if err := p.saveBinding(tx, input, space, owner); err != nil {
		return nil, err
	}
	return p.GetSettings(tx, input)
}

func (p projects) GetSettings(tx *dal.Transaction, input *model.CollabInput) (model.Object, error) {
	space, owner := input.Params["space"], jsonx.Str(input.Auth, "subject")
	var binding any
	var raw string
	err := dal.IMProjectBinding(tx, space).Scan(&raw)
	if err == nil {
		binding, err = dal.CollabObject([]byte(raw))
	}
	if err != nil && !dal.IsMissing(err) {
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

func (p projects) saveBinding(tx *dal.Transaction, input *model.CollabInput, space, owner string) error {
	body := input.Body
	if !jsonx.Shape(body, map[string]jsonx.Rule{"request_id": protocol.ValidID, "provider": model.IMChannelID, "bot_id": protocol.ValidID,
		"chat_id": protocol.ValidID, "allowed_senders": validSenders},
		map[string]jsonx.Rule{"chat_name": model.IMText(160), "disable_reactions": jsonx.Boolean}) {
		return model.Invalid
	}
	provider := p.provider(jsonx.Str(body, "provider"))
	if !availableBot(provider, jsonx.Str(body, "bot_id"), owner) {
		return model.Forbidden
	}
	if input.Space["state"] == "finished" {
		return model.Conflict
	}
	data := protocol.JSONBytes(policy.PublicFields(body, "provider", "bot_id", "chat_id", "chat_name", "allowed_senders", "disable_reactions"))
	binding := model.IMBinding{SpaceID: space, Revision: policy.RandomCollabID()}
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

func (p projects) Bindings(ctx context.Context, store *dal.Store, channel string) ([]model.IMBinding, error) {
	provider := p.provider(channel)
	if provider == nil {
		return nil, nil
	}
	candidates, err := dal.IMBindings(ctx, store.DB, channel)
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

func (p projects) AuthorizeBinding(tx *dal.Transaction, b model.IMBinding) (space, binding model.Object, err error) {
	var raw string
	if err = dal.IMLookupBinding(tx, b).Scan(&raw); err != nil {
		if dal.IsMissing(err) {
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
	if jsonx.Str(binding, "bot_id") != b.BotID || !availableBot(p.provider(b.Provider), b.BotID, jsonx.Str(space, "owner_id")) {
		return nil, nil, model.ErrIMBindingInactive
	}
	return space, binding, nil
}

func (projects) MessageMatchesBinding(body, binding model.Object) bool {
	origin := jsonx.Obj(body, "origin")
	sender := jsonx.Str(origin, "sender_id")
	if sender == "" {
		sender = jsonx.Str(origin, "sender_open_id")
	}
	return origin["channel"] == binding["provider"] && origin["chat_id"] == binding["chat_id"] &&
		jsonx.Has(jsonx.Obj(binding, "allowed_senders"), sender)
}
