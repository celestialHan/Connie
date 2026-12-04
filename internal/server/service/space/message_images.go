package space

import (
	"database/sql"
	"errors"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func (c *Request) saveMessageImages(message string) ([]model.Object, error) {
	images := make([]model.Object, 0, len(c.MessageImages))
	for _, image := range c.MessageImages {
		id := collab.RandomCollabID()
		image.Metadata = collab.PublicFields(image.Metadata, "media_type", "size", "hash")
		image.Metadata["image_id"] = id
		if err := dal.InsertMessageAttachment(c.Tx, c.Params["space"], message, id, image); err != nil {
			return nil, err
		}
		c.MessageImagesReferenced = true
		images = append(images, image.Metadata)
	}
	return images, nil
}

func (c *Request) ReadMessageImage() error {
	message, id := c.Params["message"], c.Params["image"]
	if !wirejson.ID(message) || !wirejson.ID(id) {
		return model.Invalid
	}
	image, err := dal.ReadMessageAttachment(c.Tx, c.Params["space"], message, id)
	if errors.Is(err, sql.ErrNoRows) {
		return model.NotFound
	}
	c.MessageImage = image
	return err
}
