package managed

import (
	"fmt"
	"os"
	"path/filepath"
)

func (r *host) stageImages(images []Image) (string, []string, error) {
	if len(images) == 0 {
		return "", nil, nil
	}
	dir, err := os.MkdirTemp(r.home, "turn-images-")
	if err != nil {
		return "", nil, err
	}
	paths := make([]string, 0, len(images))
	for i, image := range images {
		ext := map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp"}[image.MediaType]
		if ext == "" {
			_ = os.RemoveAll(dir)
			return "", nil, fmt.Errorf("unsupported message image type")
		}
		path := filepath.Join(dir, fmt.Sprintf("%d.%s", i, ext))
		if err := os.WriteFile(path, image.Bytes, 0600); err != nil {
			_ = os.RemoveAll(dir)
			return "", nil, err
		}
		paths = append(paths, path)
	}
	return dir, paths, nil
}

func (b *binding) clearImages() {
	if b.imageDir != "" {
		_ = os.RemoveAll(b.imageDir)
		b.imageDir = ""
	}
}
