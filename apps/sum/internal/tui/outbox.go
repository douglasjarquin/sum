package tui

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func savePending(dir string, req protocol.Request) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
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
	if err := os.Remove(filepath.Join(dir, id+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(dir)
}
func loadPending(dir, space string) (*protocol.Request, error) {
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
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var req protocol.Request
		if err = json.Unmarshal(data, &req); err != nil {
			return nil, err
		}
		_, idErr := hex.DecodeString(req.RequestID)
		if (req.Command != "send" && req.Command != "save-view" && req.Command != "continue-attempt" && req.Command != "cancel-attempt" && req.Command != "save-skill-source" && req.Command != "propose-memory" && req.Command != "save-project") || req.RequestID+".json" != entry.Name() || len(req.RequestID) != 32 || idErr != nil {
			return nil, errors.New("invalid pending request")
		}
		if req.Space == space {
			return &req, nil
		}
	}
	return nil, nil
}
