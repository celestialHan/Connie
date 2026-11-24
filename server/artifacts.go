package server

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
)

type artifact struct {
	Hash     string
	Size     int64
	Media    string
	LocalRef string
	Key      string
}

func loadArtifact(tx *sql.Tx, taskID, id string) (*artifact, error) {
	var a artifact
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

func (s *Server) manifest(tx *sql.Tx, t *task, e Envelope) error {
	p := e.Payload
	if str(p, "content_hash") != t.Source.ContentHash {
		return hashConflict
	}
	if !t.Eligible {
		return notReady
	}
	if !s.config.media[str(p, "type")] {
		return unsupportedMedia
	}
	if num(p, "size") > maxArtifact {
		return classifiedFailure{tooLarge, "artifact_size_limit"}
	}
	taskID, id := str(p, "task_id"), str(p, "artifact_id")
	a, err := loadArtifact(tx, taskID, id)
	if err != nil {
		return err
	}
	if a != nil && a.Hash != str(p, "hash") {
		return hashConflict
	}
	replay, err := t.replay(e)
	if err != nil || replay {
		return err
	}
	if a != nil {
		if a.Size != num(p, "size") || a.Media != str(p, "type") || a.LocalRef != str(p, "local_ref") {
			return conflict
		}
	} else {
		if terminal(t.state()) && t.View.Result != nil {
			return conflict
		}
		if _, err := tx.Exec("INSERT INTO artifact(task_id,id,hash,size,media,local_ref) VALUES(?,?,?,?,?,?)",
			[]byte(taskID), []byte(id), str(p, "hash"), num(p, "size"), str(p, "type"), []byte(str(p, "local_ref"))); err != nil {
			return err
		}
	}
	t.record(e)
	return saveMockTask(tx, t)
}

// stage verifies the stream before the DB can reference it. The caller owns
// the unreferenced copy until the publication transaction begins.
func (s *Server) stage(r io.Reader, expected artifact) (key string, err error) {
	f, err := os.CreateTemp(s.dir, "blob-")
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
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, maxArtifact+1))
	if err != nil {
		return "", err
	}
	if n > maxArtifact {
		return "", classifiedFailure{tooLarge, "artifact_size_limit"}
	}
	if n != expected.Size {
		return "", classifiedFailure{invalidHash, "artifact_size_mismatch"}
	}
	if hex.EncodeToString(h.Sum(nil)) != expected.Hash {
		return "", classifiedFailure{invalidHash, "artifact_hash_mismatch"}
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
	dir, err := os.Open(s.dir)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return "", err
	}
	return filepath.Base(f.Name()), nil
}

func (s *Server) publishSeed(tx *sql.Tx, taskID, id string, input seed) error {
	a := artifact{Hash: input.Hash, Size: int64(len(input.Bytes)), Media: input.Media}
	key, err := s.stage(bytes.NewReader(input.Bytes), a)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO artifact(task_id,id,hash,size,media,storage_key) VALUES(?,?,?,?,?,?)",
		[]byte(taskID), []byte(id), a.Hash, a.Size, a.Media, key)
	return err
}

func (s *Server) publish(tx *sql.Tx, taskID, id string, a *artifact, key string) (bool, error) {
	if a.Key != "" {
		f, err := s.openVerified(a)
		if err == nil {
			return false, f.Close()
		}
		if !errors.Is(err, notReady) {
			return false, err
		}
		// A verified re-upload may restore a missing or damaged copy.
	} else {
		var used int64
		err := tx.QueryRow("SELECT coalesce(sum(size),0) FROM artifact WHERE task_id=? AND storage_key IS NOT NULL", []byte(taskID)).Scan(&used)
		if err != nil {
			return false, err
		}
		if used+a.Size > maxTaskBytes {
			return false, classifiedFailure{tooLarge, "artifact_quota_exceeded"}
		}
	}
	_, err := tx.Exec("UPDATE artifact SET storage_key=? WHERE task_id=? AND id=?", key, []byte(taskID), []byte(id))
	return err == nil, err
}

func (s *Server) openVerified(a *artifact) (*os.File, error) {
	if a.Key == "" || !strings.HasPrefix(a.Key, "blob-") || filepath.Base(a.Key) != a.Key {
		return nil, notReady
	}
	// Root rejects traversal outside the configured artifact directory.
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(a.Key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, notReady
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != a.Size {
		return nil, notReady
	}
	f, err := root.Open(a.Key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, notReady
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
		return nil, notReady
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
