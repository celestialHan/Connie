package serverapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func PublishArtifact(ctx context.Context, client *HTTP, path, token, id, home, file string) (map[string]any, error) {
	return PublishArtifactWithCredential(ctx, client, path, id, home, file, func(send func(token string) (map[string]any, error)) (map[string]any, error) {
		return send(token)
	})
}

func PublishArtifactWithCredential(ctx context.Context, client *HTTP, path, id, home, file string,
	withCredential func(send func(token string) (map[string]any, error)) (map[string]any, error),
) (map[string]any, error) {
	selected, err := os.Lstat(file)
	const maxArtifact = 32 * 1024 * 1024
	if err != nil || !selected.Mode().IsRegular() || selected.Size() > maxArtifact {
		return nil, ErrInvalidInput
	}
	if err := checkArtifactPath(home, file, selected); err != nil {
		return nil, err
	}
	fd, err := unix.Open(file, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), file)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, selected) || info.Size() > maxArtifact {
		return nil, ErrInvalidInput
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxArtifact+1))
	if err != nil || len(raw) > maxArtifact {
		return nil, ErrInvalidInput
	}
	sum := sha256.Sum256(raw)
	artifact := hex.EncodeToString(sum[:])
	body := map[string]any{"request_id": id, "artifact_id": artifact, "hash": artifact, "size": len(raw), "type": "application/octet-stream"}
	if _, err = withCredential(func(token string) (map[string]any, error) {
		return RequestResult(ctx, client, http.MethodPost, path, token, body)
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

func checkArtifactPath(home, file string, selected os.FileInfo) error {
	abs, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return err
	}
	blocked := errors.New("credential file cannot be published")
	privateFiles := []string{
		filepath.Join(home, "data", "daemon.db"), filepath.Join(home, "data", "daemon.db-wal"),
		filepath.Join(home, "data", "daemon.db-shm"), filepath.Join(home, "data", "daemon.db-journal"),
		filepath.Join(home, "user.json"), filepath.Join(home, "daemon.json"), filepath.Join(home, "config", "identity.json"),
		filepath.Join(home, "config", "server.json"), filepath.Join(home, "run", "instance.json"),
		filepath.Join(home, "router-home", "auth.json"), filepath.Join(home, "worker-home", "auth.json"),
		filepath.Join(home, "router-home", "config.toml"), filepath.Join(home, "worker-home", "config.toml"),
		filepath.Join(home, "daemon-token"), filepath.Join(home, "run", "daemon-token"),
		filepath.Join(home, "runtime", "daemon-token"),
	}
	if userHome, err := os.UserHomeDir(); err == nil {
		privateFiles = append(privateFiles, filepath.Join(userHome, ".codex", "auth.json"))
	}
	// Check only managed binding locations, including earlier flat layouts.
	for _, pattern := range []string{"*/binding.json", "*/*/binding.json"} {
		// Read the managed directory by name so literal glob characters in home
		// cannot change which binding paths are enumerated.
		bindings, err := filepath.Glob(filepath.Join(escapeGlob(home), "sessions", pattern))
		if err != nil {
			return err
		}
		privateFiles = append(privateFiles, bindings...)
	}
	for _, path := range privateFiles {
		if info, err := os.Stat(path); err == nil && os.SameFile(info, selected) {
			return blocked
		}
	}
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		resolvedHome = home
	}
	for _, path := range []string{abs, resolved} {
		for _, root := range []string{home, resolvedHome} {
			relative, err := filepath.Rel(root, path)
			if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				continue
			}
			parts := strings.Split(relative, string(filepath.Separator))
			switch strings.ToLower(parts[0]) {
			case "config", "sessions", "router-home", "worker-home":
				return blocked
			case "run", "runtime":
			default:
				parts = parts[:1]
			}
			for _, part := range parts {
				switch strings.ToLower(part) {
				case "auth", "auth.json", "credential", "credentials", "credential.json", "credentials.json",
					"daemon-token", "daemon-token.json", "connection.json", "daemon.json", "user.json":
					return blocked
				}
			}
		}
	}
	return nil
}

func escapeGlob(path string) string {
	return strings.NewReplacer(`\`, `\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(path)
}
