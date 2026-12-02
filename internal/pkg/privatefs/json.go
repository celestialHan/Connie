package privatefs

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func ReadJSON(path string, out any) error {
	if err := CheckDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	f, err := Open(path, os.O_RDONLY, false)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (1024*1024)+1))
	if err != nil {
		return err
	}
	if len(raw) > 1024*1024 {
		return errors.New("private JSON exceeds limit")
	}
	return json.Unmarshal(raw, out)
}

func Write(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := CheckDirectory(dir); err != nil {
		return err
	}
	existing, err := Open(path, os.O_RDONLY, false)
	if err == nil {
		existing.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temp, err := os.CreateTemp(dir, ".connie-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	if _, err = temp.Write(raw); err != nil {
		return err
	}
	if err = temp.Sync(); err != nil {
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	if err = os.Rename(temp.Name(), path); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func WriteJSON(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return Write(path, raw)
}
