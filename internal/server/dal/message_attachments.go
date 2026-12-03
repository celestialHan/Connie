package dal

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"connie/internal/pkg/wirejson"
	"connie/internal/server/model"
)

type MessageAttachments struct{ Dir string }

var errInvalidMessageAttachment = errors.New("message attachment storage integrity check failed")

func (s MessageAttachments) Stage(image model.MessageImage) (_ string, err error) {
	f, err := os.CreateTemp(s.Dir, "attachment-")
	if err != nil {
		return "", err
	}
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), bytes.NewReader(image.Bytes))
	if err != nil {
		return "", err
	}
	if n != wirejson.Num(image.Metadata, "size") || hex.EncodeToString(h.Sum(nil)) != wirejson.Str(image.Metadata, "hash") {
		return "", errInvalidMessageAttachment
	}
	if err := f.Chmod(0400); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	dir, err := os.Open(s.Dir)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return "", err
	}
	return filepath.Base(f.Name()), nil
}

func (s MessageAttachments) OpenVerified(image model.MessageImage) (_ *os.File, err error) {
	key := image.StorageKey
	size := wirejson.Num(image.Metadata, "size")
	if !strings.HasPrefix(key, "attachment-") || filepath.Base(key) != key || strings.ContainsAny(key, `/\`) ||
		size <= 0 || size > model.MaxMessageImage {
		return nil, errInvalidMessageAttachment
	}
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(key)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return nil, errInvalidMessageAttachment
	}
	f, err := root.Open(key)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, size+1))
	if err != nil {
		return nil, err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != wirejson.Str(image.Metadata, "hash") {
		return nil, errInvalidMessageAttachment
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return f, nil
}

// Remove releases a file owned by a request. The key comes from Stage.
func (s MessageAttachments) Remove(key string) error {
	return os.Remove(filepath.Join(s.Dir, key))
}
