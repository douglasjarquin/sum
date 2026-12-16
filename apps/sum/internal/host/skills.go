package host

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"golang.org/x/sys/unix"
)

func hashSkillContent(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// writeSkillAtomically replaces the configured skill inside its registered
// root after checking the exact content version the caller edited. The final
// rename prevents partial files and avoids writing through a replaced symlink.
func writeSkillAtomically(source store.SkillSource, content, expectedVersion string) (string, error) {
	if !utf8.ValidString(content) || len(content) > 256*1024 {
		return "", errors.New("Skill source content must be bounded UTF-8")
	}
	root, err := os.OpenRoot(source.Root)
	if err != nil {
		return "", err
	}
	defer root.Close()
	current, err := root.OpenFile(source.RelativePath, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	info, err := current.Stat()
	if err != nil {
		current.Close()
		return "", err
	}
	if !info.Mode().IsRegular() {
		current.Close()
		return "", errors.New("Skill source is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(current, 256*1024+1))
	current.Close()
	if err != nil {
		return "", err
	}
	if len(data) > 256*1024 || !utf8.Valid(data) {
		return "", errors.New("Skill source is not bounded UTF-8")
	}
	if currentVersion := hashSkillContent(data); currentVersion != expectedVersion {
		return "", &store.ContentConflictError{Resource: "skill source", ExpectedVersion: expectedVersion, CurrentVersion: currentVersion}
	}
	var suffix [12]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		return "", err
	}
	dir, base := filepath.Split(source.RelativePath)
	temp := filepath.Join(dir, "."+base+".sum-"+hex.EncodeToString(suffix[:])+".tmp")
	temporary, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NONBLOCK, 0600)
	if err != nil {
		return "", err
	}
	removeTemp := true
	defer func() {
		temporary.Close()
		if removeTemp {
			_ = root.Remove(temp)
		}
	}()
	if _, err = temporary.WriteString(content); err != nil {
		return "", err
	}
	if err = temporary.Sync(); err != nil {
		return "", err
	}
	if err = temporary.Close(); err != nil {
		return "", err
	}
	if err = root.Chmod(temp, info.Mode().Perm()); err != nil {
		return "", err
	}
	if err = root.Rename(temp, source.RelativePath); err != nil {
		return "", fmt.Errorf("replace skill source: %w", err)
	}
	removeTemp = false
	updated, err := root.ReadFile(source.RelativePath)
	if err != nil {
		return "", err
	}
	newHash := hashSkillContent(updated)
	if string(updated) != content {
		return "", errors.New("skill source changed during replacement")
	}
	return newHash, nil
}

func readSkill(source store.SkillSource) (protocol.Skill, error) {
	var skill protocol.Skill
	root, err := os.OpenRoot(source.Root)
	if err != nil {
		return skill, err
	}
	defer root.Close()
	file, err := root.OpenFile(source.RelativePath, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return skill, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return skill, err
	}
	if !info.Mode().IsRegular() {
		return skill, errors.New("Skill source is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, 256*1024+1))
	if err != nil {
		return skill, err
	}
	if len(data) > 256*1024 {
		return skill, errors.New("Skill source exceeds 256 KiB")
	}
	if !utf8.Valid(data) {
		return skill, errors.New("Skill source is not UTF-8")
	}
	hash := sha256.Sum256(data)
	return protocol.Skill{Source: source, Content: string(data), Version: hex.EncodeToString(hash[:])}, nil
}
