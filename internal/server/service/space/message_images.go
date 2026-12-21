package space

import (
	"connie/internal/protocol"
	"connie/internal/server/dal"
	"connie/internal/server/model"
)

func (c *request) saveMessageImages(message string) ([]model.Object, error) {
	images := make([]model.Object, 0, len(c.MessageImages))
	for _, image := range c.MessageImages {
		id := policy.RandomCollabID()
		image.Metadata = policy.PublicFields(image.Metadata, "media_type", "size", "hash")
		image.Metadata["image_id"] = id
		if err := dal.InsertMessageAttachment(c.Tx, c.Params["space"], message, id, image); err != nil {
			return nil, err
		}
		c.MessageImagesReferenced = true
		images = append(images, image.Metadata)
	}
	return images, nil
}

func (c *request) ReadMessageImage() error {
	message, id := c.Params["message"], c.Params["image"]
	if !protocol.ValidID(message) || !protocol.ValidID(id) {
		return model.Invalid
	}
	image, err := dal.ReadMessageAttachment(c.Tx, c.Params["space"], message, id)
	if dal.IsMissing(err) {
		return model.NotFound
	}
	c.MessageImage = image
	return err
}
