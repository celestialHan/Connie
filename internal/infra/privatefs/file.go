package privatefs

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

var ErrLocked = errors.New("private lock is busy")

// Open validates the open descriptor before reading or changing its contents.
// Callers must establish ownership of the containing directory first.
func Open(path string, flags int, tighten bool) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	err = unix.Fstat(fd, &info)
	if err == nil && (info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Uid != uint32(os.Getuid()) || info.Nlink != 1) {
		err = errors.New("unsafe private file")
	}
	if err == nil {
		if tighten {
			err = unix.Fchmod(fd, 0600)
		} else if info.Mode&07777 != 0600 {
			err = errors.New("unsafe private file mode")
		}
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func Lock(path string, tighten bool) (*os.File, error) {
	file, err := Open(path, unix.O_CREAT|unix.O_WRONLY, tighten)
	if err != nil {
		return nil, err
	}
	err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return file, nil
}

// EnsureDirectory creates a private directory or validates an existing one.
func EnsureDirectory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	return CheckDirectory(path)
}

// CheckDirectory requires an owned private directory without symlink components.
func CheckDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm() != 0700 ||
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return errors.New("unsafe private directory")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if canonical != path {
		return errors.New("private directory contains a symbolic link")
	}
	return nil
}
