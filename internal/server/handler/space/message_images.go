package space

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/httpx"
	"connie/internal/server/model"
	"connie/internal/server/service"
)

const (
	maxMessageImages      = 4
	maxMessageImagesBytes = 8 << 20
	maxMessageMultipart   = model.MaxEnvelope + maxMessageImagesBytes + (64 << 10)
)

func DecodeMessageMultipart(r *http.Request, c *model.CollabInput) error {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" || !httpx.IdentityEncoding(r) {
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
			decoded, err := wirejson.Decode(body)
			c.Body, _ = decoded.(model.Object)
			if err != nil || !wirejson.ID(c.Body["request_id"]) {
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
			if !wirejson.Enum("image/png", "image/jpeg", "image/gif", "image/webp")(mediaType) {
				return model.Invalid
			}
			c.MessageImages = append(c.MessageImages, model.MessageImage{
				Metadata: model.Object{"media_type": mediaType, "size": json.Number(strconv.Itoa(len(payload))), "hash": service.Digest(payload)},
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

func WriteMessageImage(w http.ResponseWriter, status int, mediaType string, size int64, file io.Reader) error {
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(status)
	_, err := io.CopyN(w, file, size)
	return err
}
