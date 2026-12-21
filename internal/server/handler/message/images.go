package message

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"

	"connie/internal/infra/jsonx"
	"connie/internal/protocol"
	"connie/internal/server/handler/request"
	"connie/internal/server/model"
	"connie/internal/server/service/coordination"
)

const (
	maxMessageImages      = 4
	maxMessageImagesBytes = 8 << 20
	maxMessageMultipart   = model.MaxEnvelope + maxMessageImagesBytes + (64 << 10)
)

func decodeMessageMultipart(r *http.Request, c *model.CollabInput) error {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" {
		return model.Invalid
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxMessageMultipart+1))
	if err != nil {
		return model.Invalid
	}
	if len(raw) > maxMessageMultipart {
		return model.TooLarge
	}
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	total := 0
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil || part.Header.Get("Content-Transfer-Encoding") != "" {
			return model.Invalid
		}
		switch part.FormName() {
		case "message":
			if c.Body != nil || part.FileName() != "" {
				return model.Invalid
			}
			body, err := io.ReadAll(io.LimitReader(part, model.MaxEnvelope+1))
			if err != nil {
				return model.Invalid
			}
			if len(body) > model.MaxEnvelope {
				return model.TooLarge
			}
			decoded, err := protocol.DecodeJSON(body)
			c.Body, _ = decoded.(model.Object)
			if err != nil || !protocol.ValidID(c.Body["request_id"]) {
				return model.Invalid
			}
		case "images":
			if len(c.MessageImages) == maxMessageImages {
				return model.TooLarge
			}
			payload, err := io.ReadAll(io.LimitReader(part, model.MaxMessageImage+1))
			if err != nil {
				return model.Invalid
			}
			total += len(payload)
			if len(payload) > model.MaxMessageImage || total > maxMessageImagesBytes {
				return model.TooLarge
			}
			mediaType := http.DetectContentType(payload)
			if !jsonx.Enum("image/png", "image/jpeg", "image/gif", "image/webp")(mediaType) {
				return model.Invalid
			}
			c.MessageImages = append(c.MessageImages, model.MessageImage{
				Metadata: model.Object{"media_type": mediaType, "size": json.Number(strconv.Itoa(len(payload))), "hash": coordination.NewRules().Digest(payload)},
				Bytes:    payload,
			})
		default:
			return model.Invalid
		}
	}
	if c.Body == nil || len(c.MessageImages) == 0 {
		return model.Invalid
	}
	return nil
}

type ImageHandler struct {
	Service coordination.Service
}

func (h ImageHandler) GetMessageImage(w http.ResponseWriter, r *http.Request, input *model.CollabInput, action coordination.Action, execute request.Executor) {
	action.DecodeErr = request.Decode(r, input)
	action.Operation = func(c coordination.Request) (model.Object, error) {
		return nil, c.ReadMessageImage()
	}
	input.Trace.Stage, input.Trace.Err = execute(r.Context(), input, action)
	if input.Trace.Err != nil {
		return
	}

	// Verify and stream bytes only after the metadata transaction has committed.
	if h.Service == nil {
		input.Trace.Err = model.Unavailable
		return
	}
	image := input.MessageImage
	file, err := h.Service.OpenMessageImage(image)
	if err != nil {
		input.Trace.Err = err
		return
	}
	defer file.Close()
	mediaType := jsonx.Str(image.Metadata, "media_type")
	size := jsonx.Num(image.Metadata, "size")
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(input.Route.Status)
	_, input.Trace.Err = io.CopyN(w, file, size)
}
