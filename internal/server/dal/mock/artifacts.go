package mock

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"connie/internal/server/model"
)

type Artifact = model.Artifact

type Artifacts struct{ Dir string }

func LoadArtifact(tx *sql.Tx, taskID, id string) (*Artifact, error) {
	var a Artifact
	err := tx.QueryRow("SELECT hash,size,media,coalesce(local_ref,''),coalesce(storage_key,'') FROM artifact WHERE task_id=? AND id=?", []byte(taskID), []byte(id)).
		Scan(&a.Hash, &a.Size, &a.Media, &a.LocalRef, &a.Key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// stage verifies the stream before the DB can reference it. The caller owns
// the unreferenced copy until the publication transaction begins.
func (s Artifacts) Stage(r io.Reader, expected Artifact) (key string, err error) {
	f, err := os.CreateTemp(s.Dir, "blob-")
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
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, model.MaxArtifact+1))
	if err != nil {
		return "", err
	}
	if n > model.MaxArtifact {
		return "", model.ClassifiedFailure{Err: model.TooLarge, Reason: "artifact_size_limit"}
	}
	if n != expected.Size {
		return "", model.ClassifiedFailure{Err: model.InvalidHash, Reason: "artifact_size_mismatch"}
	}
	if hex.EncodeToString(h.Sum(nil)) != expected.Hash {
		return "", model.ClassifiedFailure{Err: model.InvalidHash, Reason: "artifact_hash_mismatch"}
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

func (s Artifacts) PublishSeed(tx *sql.Tx, taskID, id string, input model.Seed) error {
	a := Artifact{Hash: input.Hash, Size: int64(len(input.Bytes)), Media: input.Media}
	key, err := s.Stage(bytes.NewReader(input.Bytes), a)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO artifact(task_id,id,hash,size,media,storage_key) VALUES(?,?,?,?,?,?)",
		[]byte(taskID), []byte(id), a.Hash, a.Size, a.Media, key)
	return err
}

func (s Artifacts) Publish(tx *sql.Tx, taskID, id string, a *Artifact, key string) (bool, error) {
	if a.Key != "" {
		f, err := s.OpenVerified(a)
		if err == nil {
			return false, f.Close()
		}
		if !errors.Is(err, model.NotReady) {
			return false, err
		}
		// A verified re-upload may restore a missing or damaged copy.
	} else {
		var used int64
		err := tx.QueryRow("SELECT coalesce(sum(size),0) FROM artifact WHERE task_id=? AND storage_key IS NOT NULL", []byte(taskID)).Scan(&used)
		if err != nil {
			return false, err
		}
		if used+a.Size > model.MaxTaskBytes {
			return false, model.ClassifiedFailure{Err: model.TooLarge, Reason: "artifact_quota_exceeded"}
		}
	}
	_, err := tx.Exec("UPDATE artifact SET storage_key=? WHERE task_id=? AND id=?", key, []byte(taskID), []byte(id))
	return err == nil, err
}

func (s Artifacts) OpenVerified(a *Artifact) (*os.File, error) {
	if a.Key == "" || !strings.HasPrefix(a.Key, "blob-") || filepath.Base(a.Key) != a.Key {
		return nil, model.NotReady
	}
	// Root rejects traversal outside the configured Artifact directory.
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(a.Key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, model.NotReady
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != a.Size {
		return nil, model.NotReady
	}
	f, err := root.Open(a.Key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, model.NotReady
	}
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, a.Size+1))
	if err != nil {
		f.Close()
		return nil, err
	}
	if n != a.Size || hex.EncodeToString(h.Sum(nil)) != a.Hash {
		f.Close()
		return nil, model.NotReady
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (s Artifacts) Remove(key string) { _ = os.Remove(filepath.Join(s.Dir, key)) }
