package auth

import (
	"context"

	"connie/internal/infra/jsonx"
)

type Service interface {
	Handle(ctx context.Context, session string, req Request) (jsonx.Object, int)
}

// An unconfigured owner must leave login disabled, including at the interface boundary.
func OpenGoogle(home string) (Service, error) {
	login, err := loadGoogle(home)
	if login == nil || err != nil {
		return nil, err
	}
	return login, nil
}
