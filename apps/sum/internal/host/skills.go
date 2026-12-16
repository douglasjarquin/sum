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

var skillWritePreRenameHook func()

func hashSkillContent(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func hashSkillFile(root *os.Root, relative string) (string, error) {
	file, err := root.OpenFile(relative, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("Skill source is not a regular file")
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func readSkillFile(root *os.Root, relative string) ([]byte, os.FileMode, error) {
	file, err := root.OpenFile(relative, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("Skill source is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, 256*1024+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > 256*1024 || !utf8.Valid(data) {
		return nil, 0, errors.New("Skill source is not bounded UTF-8")
	}
	return data, info.Mode().Perm(), nil
}

func writeSkillTemporary(root *os.Root, relative, content string, mode os.FileMode) (string, error) {
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	dir, base := filepath.Split(relative)
	temp := filepath.Join(dir, "."+base+".sum-"+hex.EncodeToString(suffix[:])+".tmp")
	temporary, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NONBLOCK, 0600)
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		temporary.Close()
		if !keep {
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
	if err = root.Chmod(temp, mode); err != nil {
		return "", err
	}
	keep = true
	return temp, nil
}

func syncSkillDirectory(root *os.Root, relative string) error {
	dir, _ := filepath.Split(relative)
	if dir == "" {
		dir = "."
	} else {
		dir = filepath.Clean(dir)
	}
	directory, err := root.OpenFile(dir, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func restoreSkillFile(source store.SkillSource, original []byte, replacementHash string, mode os.FileMode) error {
	root, err := os.OpenRoot(source.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	temp, err := writeSkillTemporary(root, source.RelativePath, string(original), mode)
	if err != nil {
		return err
	}
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = root.Remove(temp)
		}
	}()
	liveHash, err := hashSkillFile(root, source.RelativePath)
	if err != nil {
		return fmt.Errorf("hash skill source before restore: %w", err)
	}
	if liveHash == replacementHash {
		if err = root.Rename(temp, source.RelativePath); err != nil {
			return fmt.Errorf("restore skill source: %w", err)
		}
		removeTemp = false
		return syncSkillDirectory(root, source.RelativePath)
	}
	if liveHash == hashSkillContent(original) {
		return nil
	}
	return &store.ContentConflictError{Resource: "skill source rollback", ExpectedVersion: replacementHash, CurrentVersion: liveHash}
}

// writeSkillAtomically replaces the configured skill inside its registered
// root after checking the exact content version the caller edited. The final
// rename prevents partial files and avoids writing through a replaced symlink.
func writeSkillAtomically(source store.SkillSource, content, expectedVersion string) (store.SkillWriteResult, error) {
	var result store.SkillWriteResult
	if !utf8.ValidString(content) || len(content) > 256*1024 {
		return result, errors.New("Skill source content must be bounded UTF-8")
	}
	replacementHash := hashSkillContent([]byte(content))
	root, err := os.OpenRoot(source.Root)
	if err != nil {
		return result, err
	}
	defer root.Close()
	original, mode, err := readSkillFile(root, source.RelativePath)
	if err != nil {
		return result, err
	}
	if currentVersion := hashSkillContent(original); currentVersion != expectedVersion {
		return result, &store.ContentConflictError{Resource: "skill source", ExpectedVersion: expectedVersion, CurrentVersion: currentVersion}
	}
	temp, err := writeSkillTemporary(root, source.RelativePath, content, mode)
	if err != nil {
		return result, err
	}
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = root.Remove(temp)
		}
	}()
	if skillWritePreRenameHook != nil {
		skillWritePreRenameHook()
	}
	current, _, err := readSkillFile(root, source.RelativePath)
	if err != nil {
		return result, err
	}
	if currentVersion := hashSkillContent(current); currentVersion != expectedVersion {
		return result, &store.ContentConflictError{Resource: "skill source", ExpectedVersion: expectedVersion, CurrentVersion: currentVersion}
	}
	if err = root.Rename(temp, source.RelativePath); err != nil {
		return result, fmt.Errorf("replace skill source: %w", err)
	}
	removeTemp = false
	restore := func() error {
		return restoreSkillFile(source, original, replacementHash, mode)
	}
	restoreOnError := func(err error) (store.SkillWriteResult, error) {
		if restoreErr := restore(); restoreErr != nil {
			return result, errors.Join(err, fmt.Errorf("restore skill source file: %w", restoreErr))
		}
		return result, err
	}
	if err = syncSkillDirectory(root, source.RelativePath); err != nil {
		return restoreOnError(err)
	}
	updated, _, err := readSkillFile(root, source.RelativePath)
	if err != nil {
		return restoreOnError(err)
	}
	if string(updated) != content {
		return restoreOnError(errors.New("skill source changed during replacement"))
	}
	result.ContentHash = replacementHash
	result.Restore = restore
	return result, nil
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
