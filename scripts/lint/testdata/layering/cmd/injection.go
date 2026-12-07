package fixture

import (
	"connie/internal/server/handler"
	"connie/internal/server/service"
)

func Read() string {
	return handler.Read(service.NewReader())
}
