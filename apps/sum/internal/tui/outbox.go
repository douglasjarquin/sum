package tui

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"golang.org/x/sys/unix"
)

func privateOutboxPath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm()&0077 != 0 || (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return errors.New("outbox path must be private and owned by the current user")
	}
	return nil
}
func savePending(dir string, req protocol.Request) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := privateOutboxPath(dir, true); err != nil {
		return err
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(name, filepath.Join(dir, req.RequestID+".json")); err != nil {
		return err
	}
	return syncDir(dir)
}
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func clearPending(dir, id string) error {
	if err := privateOutboxPath(dir, true); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, id+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(dir)
}
func validPendingCommand(command string) bool {
	switch command {
	case "send", "save-view", "continue-attempt", "cancel-attempt", "save-skill-source", "propose-memory", "save-project", "edit-memory", "edit-skill", "save-custom-view", "invoke-view-action":
		return true
	default:
		return false
	}
}

func loadPending(dir, space string) (*protocol.Request, error) {
	if err := privateOutboxPath(dir, true); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := privateOutboxPath(path, false); err != nil {
			return nil, err
		}
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		file := os.NewFile(uintptr(fd), path)
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return nil, err
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || owner.Uid != uint32(os.Getuid()) {
			file.Close()
			return nil, errors.New("pending request must be private and owned by the current user")
		}
		data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
		closeErr := file.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(data) > 1024*1024 {
			return nil, errors.New("pending request is too large")
		}
		var req protocol.Request
		if err = json.Unmarshal(data, &req); err != nil {
			return nil, err
		}
		_, idErr := hex.DecodeString(req.RequestID)
		if !validPendingCommand(req.Command) || req.RequestID+".json" != entry.Name() || len(req.RequestID) != 32 || idErr != nil {
			return nil, errors.New("invalid pending request")
		}
		if req.Space == space {
			return &req, nil
		}
	}
	return nil, nil
}
