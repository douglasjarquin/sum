// Package runlock coordinates host startup and runtime replacement outside the runtime directory.
package runlock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// ErrContended reports that another lifecycle operation already holds the
// runtime transition lock.
var ErrContended = errors.New("runtime transition lock is already held")

// CanonicalPath resolves every existing symlink in path, including symlinks in
// ancestors, while preserving nonexistent trailing path elements.
func CanonicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	current := filepath.Clean(absolute)
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for _, element := range suffix {
				resolved = filepath.Join(resolved, element)
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return filepath.Clean(absolute), nil
		}
		suffix = append([]string{filepath.Base(current)}, suffix...)
		current = parent
	}
}

// Path returns the canonical adjacent transition-lock path for runtimeDir.
func Path(runtimeDir string) (string, error) {
	canonical, err := CanonicalPath(runtimeDir)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(canonical)
	name := "." + filepath.Base(canonical) + ".runtime.lock"
	return filepath.Join(parent, name), nil
}

// Acquire takes a shared or exclusive non-blocking flock on the adjacent
// transition lock. The lock file is deliberately outside runtimeDir so moving
// the runtime directory cannot move the mutual-exclusion inode.
func Acquire(runtimeDir string, exclusive bool) (*os.File, error) {
	path, err := Path(runtimeDir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), path)
	info, err := lock.Stat()
	if err != nil {
		lock.Close()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Getuid()) {
		lock.Close()
		return nil, errors.New("runtime transition lock must be an owner-only regular file")
	}
	operation := unix.LOCK_SH
	if exclusive {
		operation = unix.LOCK_EX
	}
	if err = unix.Flock(int(lock.Fd()), operation|unix.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrContended
		}
		return nil, fmt.Errorf("acquire runtime transition lock: %w", err)
	}
	return lock, nil
}

// Release unlocks and closes a transition lock.
func Release(lock *os.File) error {
	if lock == nil {
		return nil
	}
	unlockErr := unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	closeErr := lock.Close()
	return errors.Join(unlockErr, closeErr)
}
