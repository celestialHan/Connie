package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"connie/server/internal/daemon"
	"golang.org/x/sys/unix"
)

func publishArtifact(ctx context.Context, client *daemon.HTTP, path, token, id, file string) (map[string]any, error) {
	return publishArtifactWithCredential(ctx, client, path, id, file, func(send func(string) (map[string]any, error)) (map[string]any, error) {
		return send(token)
	})
}

func publishArtifactWithCredential(ctx context.Context, client *daemon.HTTP, path, id, file string,
	withCredential func(func(string) (map[string]any, error)) (map[string]any, error),
) (map[string]any, error) {
	selected, err := os.Lstat(file)
	const maxArtifact = 32 * 1024 * 1024
	if err != nil || !selected.Mode().IsRegular() || selected.Size() > maxArtifact {
		return nil, flag.ErrHelp
	}
	// Resolve aliases by metadata before opening the selected input.
	if home, e := os.UserHomeDir(); e == nil {
		protected, e := os.Stat(filepath.Join(home, ".codex", "auth.json"))
		if e == nil && os.SameFile(protected, selected) {
			return nil, errors.New("credential file cannot be published")
		}
	}
	fd, err := unix.Open(file, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), file)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, selected) || info.Size() > maxArtifact {
		return nil, flag.ErrHelp
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxArtifact+1))
	if err != nil || len(raw) > maxArtifact {
		return nil, flag.ErrHelp
	}
	sum := sha256.Sum256(raw)
	artifact := hex.EncodeToString(sum[:])
	body := map[string]any{"request_id": id, "artifact_id": artifact, "hash": artifact, "size": len(raw), "type": "application/octet-stream"}
	if _, err = withCredential(func(token string) (map[string]any, error) {
		return collabRequest(ctx, client, http.MethodPost, path, token, body)
	}); err != nil {
		return nil, err
	}
	return withCredential(func(token string) (map[string]any, error) {
		if _, err := client.Request(ctx, http.MethodPut, path+"/"+artifact, token, raw, 64*1024); err != nil {
			return nil, err
		}
		return map[string]any{"state": "published", "artifact_id": artifact}, nil
	})
}
