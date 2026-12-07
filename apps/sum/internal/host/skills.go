package host

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"unicode/utf8"
)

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
