package main

import (
	"errors"
	"os"
	"sync"
	"syscall"
)

const maxLogBytes = 1024 * 1024

// A managed logger keeps one previous generation and never follows links.
type managedLog struct {
	path string
	mu   sync.Mutex
}

func (l *managedLog) open() (*os.File, int64, error) {
	fd, err := syscall.Open(l.path, syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, 0, err
	}
	var info syscall.Stat_t
	if syscall.Fstat(fd, &info) != nil || info.Mode&syscall.S_IFMT != syscall.S_IFREG ||
		info.Uid != uint32(os.Getuid()) || info.Nlink != 1 || syscall.Fchmod(fd, 0600) != nil {
		syscall.Close(fd)
		return nil, 0, errors.New("unsafe managed log")
	}
	return os.NewFile(uintptr(fd), l.path), info.Size, nil
}

func (l *managedLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	file, size, err := l.open()
	if err != nil {
		return 0, err
	}
	if size+int64(len(data)) > maxLogBytes {
		if err = file.Close(); err != nil {
			return 0, err
		}
		if err = os.Rename(l.path, l.path+".1"); err != nil {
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
