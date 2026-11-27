package diag

import (
	"connie/server/internal/privatefs"
	"os"
	"sync"
	"syscall"
)

const MaxLogBytes = 1024 * 1024

// A managed logger keeps one previous generation and never follows links.
type ManagedLog struct {
	Path string
	mu   sync.Mutex
}

func (l *ManagedLog) open() (*os.File, int64, error) {
	file, err := privatefs.Open(l.Path, syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CREAT, true)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, err
	}
	return file, info.Size(), nil
}

func (l *ManagedLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	file, size, err := l.open()
	if err != nil {
		return 0, err
	}
	if size+int64(len(data)) > MaxLogBytes {
		if err = file.Close(); err != nil {
			return 0, err
		}
		if err = os.Rename(l.Path, l.Path+".1"); err != nil {
			return 0, err
		}
		file, _, err = l.open()
		if err != nil {
			return 0, err
		}
	}
	defer file.Close()
	return file.Write(data)
}
