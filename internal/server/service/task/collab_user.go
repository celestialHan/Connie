package task

import (
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

func (c *request) SpaceArtifacts(task string) ([]model.Object, error) {
	return dal.SpaceArtifacts(c.Tx, c.Params["space"], task)
}
