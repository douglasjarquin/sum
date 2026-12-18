package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func projectRootForPath(ctx context.Context, projects []store.Project, path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	best := ""
	configuredBest := ""
	for _, project := range projects {
		configured := filepath.Clean(project.Root)
		root := configured
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		if clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			if len(root) > len(best) {
				best = root
				configuredBest = configured
			}
		}
	}
	if configuredBest != "" {
		return configuredBest
	}
	sourceCommonDir := gitCommonDir(ctx, clean)
	if sourceCommonDir == "" {
		return ""
	}
	for _, project := range projects {
		configured := filepath.Clean(project.Root)
		root := configured
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		if gitCommonDir(ctx, root) == sourceCommonDir && len(root) > len(best) {
			best = root
			configuredBest = configured
		}
	}
	return configuredBest
}

type workerKnowledgeHandoff struct {
	Ref     string
	Path    string
	Sources []store.ServedSource
}

type knowledgeHandoffPayload struct {
	Schema       string               `json:"schema"`
	Space        string               `json:"space"`
	TaskID       int64                `json:"task_id"`
	WorkIntentID int64                `json:"work_intent_id"`
	PreparedAt   int64                `json:"prepared_at"`
	Sources      []store.ServedSource `json:"sources"`
}

// knowledgeHandoffPath locates the ephemeral runtime handoff evidence outside
// the permanent backup-counted artifacts tree. The immutable content snapshot
// is already durable inside the backed-up SQLite database; this file is
// redundant local evidence and must never accumulate into the backup artifact
// budget.
func knowledgeHandoffPath(runtimeDir string, taskID, intentID int64, digest string) string {
	return filepath.Join(runtimeDir, "knowledge-handoffs", "task-"+strconv.FormatInt(taskID, 10), "intent-"+strconv.FormatInt(intentID, 10), digest+".json")
}

// openKnowledgeRoot opens the verified runtime directory as a containment
// root. Every handoff write is resolved inside it, so no symlink component can
// redirect artifact bytes outside the runtime.
func openKnowledgeRoot(runtimeDir string) (*os.Root, error) {
	if runtimeDir == "" || !filepath.IsAbs(runtimeDir) {
		return nil, errors.New("knowledge handoff requires an absolute runtime directory")
	}
	info, err := os.Lstat(runtimeDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("knowledge handoff runtime is not a real directory")
	}
	return os.OpenRoot(runtimeDir)
}

// mkdirPrivateRooted creates or verifies each ancestor component without
// following symlinks. Every component must be a real owner-only directory; a
// symlink, non-directory, or group/world-accessible directory is refused.
func mkdirPrivateRooted(root *os.Root, rel string) error {
	if rel == "" || rel == "." {
		return nil
	}
	if filepath.IsAbs(rel) || rel != filepath.Clean(rel) {
		return errors.New("knowledge handoff path is not a clean relative path")
	}
	current := ""
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." || part == ".." {
			return errors.New("knowledge handoff path is not a clean relative path")
		}
		if current == "" {
			current = part
		} else {
			current = current + "/" + part
		}
		info, err := root.Lstat(current)
		if err != nil {
			if !os.IsNotExist(err) {
				return err
			}
			if mkErr := root.Mkdir(current, 0700); mkErr != nil {
				// A concurrent creator may have won; re-verify rather than trust.
				info, err = root.Lstat(current)
				if err != nil {
					return mkErr
				}
			} else {
				continue
			}
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("knowledge handoff ancestor is not a real directory")
		}
		if info.Mode().Perm()&0077 != 0 {
			return errors.New("knowledge artifact directory is not owner-only")
		}
	}
	return nil
}

// writeImmutableFile writes data exactly once at rel inside root using
// rooted no-follow traversal. A pre-existing destination is accepted only when
// it is a regular single-link file with identical content; symlinks,
// hard-linked files, directories, and conflicting content are all refused.
func writeImmutableFile(root *os.Root, rel string, data []byte) error {
	rel = filepath.Clean(rel)
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "..") {
		return errors.New("knowledge handoff path escapes its runtime root")
	}
	dir := filepath.Dir(rel)
	if err := mkdirPrivateRooted(root, dir); err != nil {
		return err
	}
	if info, err := root.Lstat(rel); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("knowledge artifact destination is not a regular file")
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
			return errors.New("knowledge artifact destination is hard-linked")
		}
		existing, readErr := root.ReadFile(rel)
		if readErr != nil {
			return readErr
		}
		if bytes.Equal(existing, data) {
			return nil
		}
		return errors.New("immutable knowledge artifact conflicts with existing content")
	} else if !os.IsNotExist(err) {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tempRel := filepath.Join(dir, ".knowledge-"+hex.EncodeToString(nonce[:])+".tmp")
	temp, err := root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		temp.Close()
		_ = root.Remove(tempRel)
	}()
	if _, err = temp.Write(data); err != nil {
		return err
	}
	if err = temp.Sync(); err != nil {
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	if err = root.Link(tempRel, rel); err != nil {
		if errors.Is(err, os.ErrExist) {
			info, statErr := root.Lstat(rel)
			if statErr != nil {
				return statErr
			}
			if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("knowledge artifact destination is not a regular file")
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
				return errors.New("knowledge artifact destination is hard-linked")
			}
			existing, readErr := root.ReadFile(rel)
			if readErr == nil && bytes.Equal(existing, data) {
				return nil
			}
			if readErr != nil {
				return readErr
			}
			return errors.New("immutable knowledge artifact conflicts with existing content")
		}
		return err
	}
	if directory, openErr := root.Open(dir); openErr == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}

// prepareWorkerServedSources freezes the exact memory and skill content that
// is made available to one worker attempt. The rows start as available, not
// delivered: only RecordLaunch's started boundary or an explicit retrieval may
// prove delivery. The same bytes are written to an owner-only immutable runtime
// artifact whose digest is the handoff reference stored with every row.
func (h *Host) prepareWorkerServedSources(ctx context.Context, space, sourceRoot string, taskID, intentID int64) (workerKnowledgeHandoff, error) {
	var handoff workerKnowledgeHandoff
	projects, err := h.store.Projects(ctx, space)
	if err != nil {
		return handoff, err
	}
	projectRoot := projectRootForPath(ctx, projects, sourceRoot)
	memory, err := h.store.MemorySources(ctx, space, projectRoot)
	if err != nil {
		return handoff, err
	}
	skills, err := h.store.SkillSourcesForProject(ctx, space, projectRoot)
	if err != nil {
		return handoff, err
	}
	if projectRoot == "" {
		scopedMemory := memory[:0]
		for _, item := range memory {
			if item.Scope == "space" {
				scopedMemory = append(scopedMemory, item)
			}
		}
		memory = scopedMemory
		scopedSkills := skills[:0]
		for _, item := range skills {
			if item.Scope == "space" {
				scopedSkills = append(scopedSkills, item)
			}
		}
		skills = scopedSkills
	}
	preparedAt := h.currentTime().UnixMilli()
	sources := make([]store.ServedSource, 0, len(memory)+len(skills))
	for _, item := range memory {
		root := item.ProjectRoot
		if item.Scope == "space" {
			root = ""
		}
		hash := item.ContentHash
		if hash == "" {
			hash = memoryContentHashForHost(item.Content)
		}
		sources = append(sources, store.ServedSource{SourceType: "memory", Name: item.Name, Scope: item.Scope, ProjectRoot: root, Location: item.Location, Revision: item.Revision, ContentHash: hash, Content: item.Content, ServedAt: preparedAt, DeliveryState: store.ServedSourceAvailable})
	}
	for _, item := range skills {
		skill, readErr := readSkill(item)
		if readErr != nil {
			continue
		}
		root := filepath.Clean(item.Root)
		project := root
		if item.Scope == "space" {
			project = ""
		}
		sources = append(sources, store.ServedSource{SourceType: "skill", Name: item.Name, Scope: item.Scope, ProjectRoot: project, Location: filepath.Join(root, item.RelativePath), Revision: item.Revision, ContentHash: skill.Version, Content: skill.Content, ServedAt: preparedAt, DeliveryState: store.ServedSourceAvailable})
	}
	if len(sources) > 512 {
		return handoff, errors.New("knowledge handoff exceeds the served-source safety bound")
	}
	if len(sources) == 0 {
		// No knowledge crosses with this launch, so there is nothing to evidence:
		// no artifact file, no handoff reference, and no sum_knowledge label.
		return handoff, nil
	}
	payload := knowledgeHandoffPayload{Schema: "sum-knowledge-handoff-v1", Space: space, TaskID: taskID, WorkIntentID: intentID, PreparedAt: preparedAt, Sources: sources}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return handoff, err
	}
	encoded = append(encoded, byte('\n'))
	digestBytes := sha256.Sum256(encoded)
	ref := hex.EncodeToString(digestBytes[:])
	if err = h.store.RecordServedSnapshots(ctx, space, 0, taskID, intentID, sources, store.ServedSourceAvailable, ref, preparedAt); err != nil {
		return handoff, fmt.Errorf("record immutable knowledge handoff: %w", err)
	}
	root, err := openKnowledgeRoot(h.runtimeDir)
	if err != nil {
		return handoff, err
	}
	defer root.Close()
	path := knowledgeHandoffPath(h.runtimeDir, taskID, intentID, ref)
	rel, err := filepath.Rel(h.runtimeDir, path)
	if err != nil {
		return handoff, err
	}
	if err = writeImmutableFile(root, rel, encoded); err != nil {
		return handoff, err
	}
	handoff.Ref = ref
	handoff.Path = path
	handoff.Sources = sources
	return handoff, nil
}

// rootedPrivateAncestors verifies every component of dir inside root is a real
// owner-only non-symlink directory. Any replaced ancestor — a symlink, a plain
// file, or a group/world-accessible directory — refuses the cleanup so a swap
// can never redirect removal outside the runtime tree.
func rootedPrivateAncestors(root *os.Root, dir string) bool {
	if dir == "" || dir == "." {
		return true
	}
	current := ""
	for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
		if current == "" {
			current = part
		} else {
			current = current + "/" + part
		}
		info, err := root.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
			return false
		}
	}
	return true
}

// handoffContentMatchesName verifies the target still belongs to the launch
// that wrote it: the artifact is content-addressed, so the hex digest encoded
// in its file name must match the exact bytes on disk. A replaced, truncated,
// or hard-linked file is not this launch's artifact and must survive.
func handoffContentMatchesName(root *os.Root, rel, name string) bool {
	if len(name) != len(".json")+64 || !strings.HasSuffix(name, ".json") {
		return false
	}
	for _, r := range name[:64] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	file, err := root.Open(rel)
	if err != nil {
		return false
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err = io.Copy(hasher, io.LimitReader(file, 512*1024*1024+1)); err != nil {
		return false
	}
	return hex.EncodeToString(hasher.Sum(nil)) == name[:64]
}

// removeKnowledgeHandoffArtifact best-effort removes an ephemeral handoff
// artifact whose launch never crossed HC, pruning its empty parent directories.
// Removal is rooted at the verified runtime directory with no-follow
// traversal: every ancestor under knowledge-handoffs/ must still be a real
// owner-only directory, the target must still be a regular single-link file
// whose content digest matches its content-addressed name, and pruning never
// rises above knowledge-handoffs/ itself. Any replaced ancestor or substituted
// file refuses the cleanup and leaves the filesystem untouched. The
// authoritative immutable snapshot is always the SQLite row, so removal never
// loses provenance.
func removeKnowledgeHandoffArtifact(runtimeDir, path string) {
	if path == "" || runtimeDir == "" {
		return
	}
	rel, err := filepath.Rel(runtimeDir, path)
	if err != nil {
		return
	}
	rel = filepath.Clean(rel)
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 4 || parts[0] != "knowledge-handoffs" || !strings.HasPrefix(parts[1], "task-") || !strings.HasPrefix(parts[2], "intent-") {
		return
	}
	root, err := openKnowledgeRoot(runtimeDir)
	if err != nil {
		return
	}
	defer root.Close()
	dir := filepath.Dir(rel)
	if !rootedPrivateAncestors(root, dir) {
		return
	}
	info, err := root.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
		return
	}
	if !handoffContentMatchesName(root, rel, filepath.Base(rel)) {
		return
	}
	if err = root.Remove(rel); err != nil {
		return
	}
	// Prune the intent and task directories when they are empty, verifying the
	// chain again at every step and never touching knowledge-handoffs itself.
	for depth := 0; depth < 2; depth++ {
		if dir == "" || dir == "." || dir == "knowledge-handoffs" {
			return
		}
		if !rootedPrivateAncestors(root, dir) {
			return
		}
		if err = root.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func memoryContentHashForHost(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}
