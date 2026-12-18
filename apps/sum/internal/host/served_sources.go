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
	"sync"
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
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return nil, errors.New("knowledge handoff runtime is not owned by the current user")
	}
	root, err := os.OpenRoot(runtimeDir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	if !ownedPrivateDirectoryInfo(opened) || !sameFileIdentity(info, opened) {
		_ = root.Close()
		return nil, errors.New("knowledge handoff runtime changed while it was being opened")
	}
	return root, nil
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
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
			return errors.New("knowledge artifact directory is not owned by the current user")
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

// ownedPrivateDirectoryInfo verifies the exact directory metadata used for
// handoff cleanup traversal: real directory, owner-only permissions, and
// current-user ownership.
func ownedPrivateDirectoryInfo(info os.FileInfo) bool {
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

// openVerifiedPrivateDir resolves dir one path component at a time and returns
// a pinned descriptor for the verified final directory. Each component is
// checked and opened beneath the descriptor for its parent, so a replaced
// ancestor cannot carry traversal outside the verified directory chain.
func openVerifiedPrivateDir(root *os.Root, dir string) (*os.Root, error) {
	current, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	if dir == "" || dir == "." {
		return current, nil
	}
	for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
		if part == "" || part == "." || part == ".." {
			_ = current.Close()
			return nil, errors.New("knowledge handoff path is not a clean relative path")
		}
		info, err := current.Lstat(part)
		if err != nil {
			_ = current.Close()
			return nil, err
		}
		if !ownedPrivateDirectoryInfo(info) {
			_ = current.Close()
			return nil, errors.New("knowledge handoff ancestor is not a private current-user directory")
		}
		next, err := current.OpenRoot(part)
		if err != nil {
			_ = current.Close()
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil {
			_ = next.Close()
			_ = current.Close()
			return nil, err
		}
		if !ownedPrivateDirectoryInfo(opened) || !sameFileIdentity(info, opened) {
			_ = next.Close()
			_ = current.Close()
			return nil, errors.New("knowledge handoff ancestor changed while it was being opened")
		}
		after, err := current.Lstat(part)
		if err != nil || !ownedPrivateDirectoryInfo(after) || !sameFileIdentity(after, opened) {
			_ = next.Close()
			_ = current.Close()
			return nil, errors.New("knowledge handoff ancestor changed while it was being opened")
		}
		_ = current.Close()
		current = next
	}
	return current, nil
}

func validHandoffArtifactName(name string) bool {
	if len(name) != len(".json")+64 || !strings.HasSuffix(name, ".json") {
		return false
	}
	for _, r := range name[:64] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// ownedSingleRegularFileInfo verifies the exact metadata required before an
// artifact may be isolated or removed. Hard-linked artifacts are never deleted
// because unlinking one name would not remove the user's other reference.
func ownedSingleRegularFileInfo(info os.FileInfo) bool {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1 && stat.Uid == uint32(os.Getuid())
}

func sameFileIdentity(a, b os.FileInfo) bool {
	as, aok := a.Sys().(*syscall.Stat_t)
	bs, bok := b.Sys().(*syscall.Stat_t)
	return aok && bok && as.Dev == bs.Dev && as.Ino == bs.Ino
}

// ownedRegularFileInfo verifies type and ownership without the single-link
// invariant; restoration intentionally creates a second link before removing
// the staging name.
func ownedRegularFileInfo(info os.FileInfo) bool {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func stagedEntryMatchesOpenFile(dirRoot *os.Root, file *os.File, staged string, requireSingleLink bool) bool {
	info, err := dirRoot.Lstat(staged)
	if err != nil {
		return false
	}
	opened, err := file.Stat()
	if err != nil || !sameFileIdentity(info, opened) {
		return false
	}
	if requireSingleLink {
		return ownedSingleRegularFileInfo(info) && ownedSingleRegularFileInfo(opened)
	}
	return ownedRegularFileInfo(info) && ownedRegularFileInfo(opened)
}

var knowledgeHandoffHashTestHook struct {
	sync.Mutex
	fn func()
}

func runKnowledgeHandoffHashTestHook() {
	knowledgeHandoffHashTestHook.Lock()
	fn := knowledgeHandoffHashTestHook.fn
	knowledgeHandoffHashTestHook.Unlock()
	if fn != nil {
		fn()
	}
}

// hashStagedHandoff hashes the already-open staging descriptor. The file is
// byte-limited, and the digest encoded in its content-addressed original name
// must match the exact bytes read from that descriptor.
func hashStagedHandoff(file *os.File, name string) bool {
	if !validHandoffArtifactName(name) {
		return false
	}
	hasher := sha256.New()
	buffer := make([]byte, 32*1024)
	var total int64
	first := true
	for {
		n, readErr := file.Read(buffer)
		if n > 0 {
			total += int64(n)
			if total > 512*1024*1024 {
				return false
			}
			_, _ = hasher.Write(buffer[:n])
			if first {
				first = false
				runKnowledgeHandoffHashTestHook()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil || n == 0 {
			return false
		}
	}
	return hex.EncodeToString(hasher.Sum(nil)) == name[:64]
}

// validateAndHashStagedHandoff revalidates the isolated staging entry after
// the rename, opens it without following links, and compares the opened
// descriptor's identity with the revalidated entry before hashing it. The
// caller retains and closes a successfully opened descriptor so the final
// unlink can be compared against exactly the bytes that were hashed.
func validateAndHashStagedHandoff(dirRoot *os.Root, staged, name string) (*os.File, bool) {
	info, err := dirRoot.Lstat(staged)
	if err != nil || !ownedSingleRegularFileInfo(info) {
		return nil, false
	}
	file, err := dirRoot.OpenFile(staged, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	opened, err := file.Stat()
	if err != nil || !ownedSingleRegularFileInfo(opened) || !sameFileIdentity(info, opened) {
		_ = file.Close()
		return nil, false
	}
	return file, hashStagedHandoff(file, name)
}

// removeEmptyPinnedDir removes one empty directory by name beneath its pinned
// verified parent descriptor. The final component is never re-resolved through
// the mutable ancestor chain.
func removeEmptyPinnedDir(root *os.Root, dir string) bool {
	parent, err := openVerifiedPrivateDir(root, filepath.Dir(dir))
	if err != nil {
		return false
	}
	defer parent.Close()
	name := filepath.Base(dir)
	info, err := parent.Lstat(name)
	if err != nil || !ownedPrivateDirectoryInfo(info) {
		return false
	}
	return parent.Remove(name) == nil
}

// createKnowledgeCleanupStaging allocates one unpredictable owner-only staging
// directory beneath the verified knowledge-handoffs root and returns it pinned.
func createKnowledgeCleanupStaging(handoffsRoot *os.Root) (string, *os.Root, error) {
	if err := mkdirPrivateRooted(handoffsRoot, ".cleanup"); err != nil {
		return "", nil, err
	}
	cleanupRoot, err := openVerifiedPrivateDir(handoffsRoot, ".cleanup")
	if err != nil {
		return "", nil, err
	}
	defer cleanupRoot.Close()
	for attempt := 0; attempt < 8; attempt++ {
		var nonce [16]byte
		if _, err = rand.Read(nonce[:]); err != nil {
			return "", nil, err
		}
		name := hex.EncodeToString(nonce[:])
		if err = cleanupRoot.Mkdir(name, 0700); err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", nil, err
		}
		stagingRoot, openErr := openVerifiedPrivateDir(cleanupRoot, name)
		if openErr != nil {
			return "", nil, openErr
		}
		return name, stagingRoot, nil
	}
	return "", nil, errors.New("could not allocate knowledge handoff cleanup staging directory")
}

func pruneKnowledgeCleanupStaging(handoffsRoot *os.Root, nonce string) {
	_ = removeEmptyPinnedDir(handoffsRoot, filepath.Join(".cleanup", nonce))
	_ = removeEmptyPinnedDir(handoffsRoot, ".cleanup")
}

// restoreStagedHandoff preserves a mismatched regular artifact at its original
// content-addressed name. Link refuses to clobber a replacement, so a racing
// substitute is never overwritten or hidden by cleanup.
func restoreStagedHandoff(handoffsRoot, stagingRoot *os.Root, publicRel, stagedRel string, file *os.File) {
	staged := filepath.Base(stagedRel)
	if !stagedEntryMatchesOpenFile(stagingRoot, file, staged, false) {
		return
	}
	if _, err := handoffsRoot.Lstat(publicRel); err == nil || !os.IsNotExist(err) {
		return
	}
	if err := handoffsRoot.Link(stagedRel, publicRel); err != nil {
		return
	}
	if stagedEntryMatchesOpenFile(stagingRoot, file, staged, false) {
		_ = stagingRoot.Remove(staged)
	}
}

// removeKnowledgeHandoffArtifact best-effort removes an ephemeral handoff
// artifact whose launch never crossed HC, pruning its empty parent directories.
// Removal is rooted at the verified runtime directory and traverses through
// pinned owner-only current-user directory descriptors. Before validating its
// content, the candidate is renamed into a private owner-only nonce directory
// beneath knowledge-handoffs/.cleanup, outside the shared intent namespace.
// Validation and deletion then act on the isolated pinned entry rather than on
// a public path that can be repeatedly resolved. A mismatched regular artifact
// is restored with a no-clobber hard link, while a racing replacement at the
// original name is always preserved. Pruning never rises above
// knowledge-handoffs/ itself. The authoritative immutable snapshot is always
// the SQLite row, so removal never loses provenance.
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
	handoffsRoot, err := openVerifiedPrivateDir(root, "knowledge-handoffs")
	if err != nil {
		return
	}
	defer handoffsRoot.Close()
	dir := filepath.Join(parts[1], parts[2])
	dirRoot, err := openVerifiedPrivateDir(handoffsRoot, dir)
	if err != nil {
		return
	}
	defer dirRoot.Close()
	name := filepath.Base(rel)
	if !validHandoffArtifactName(name) {
		return
	}
	info, err := dirRoot.Lstat(name)
	if err != nil || !ownedSingleRegularFileInfo(info) {
		return
	}
	nonce, stagingRoot, err := createKnowledgeCleanupStaging(handoffsRoot)
	if err != nil {
		return
	}
	defer func() {
		_ = stagingRoot.Close()
		pruneKnowledgeCleanupStaging(handoffsRoot, nonce)
	}()
	publicRel := filepath.Join(dir, name)
	stagedRel := filepath.Join(".cleanup", nonce, name)
	if err = handoffsRoot.Rename(publicRel, stagedRel); err != nil {
		return
	}
	file, valid := validateAndHashStagedHandoff(stagingRoot, name, name)
	if file == nil {
		return
	}
	defer file.Close()
	if !valid {
		restoreStagedHandoff(handoffsRoot, stagingRoot, publicRel, stagedRel, file)
		return
	}
	// POSIX unlinkat cannot atomically condition removal on an open descriptor,
	// so the following comparison is a fail-closed race detector rather than an
	// authority boundary: same-UID processes with write access to this private
	// runtime tree share OS-level authority.
	if !stagedEntryMatchesOpenFile(stagingRoot, file, name, true) {
		return
	}
	if err = stagingRoot.Remove(name); err != nil {
		return
	}
	// Prune the intent and task directories when they are empty, verifying the
	// chain again at every step and never touching knowledge-handoffs itself.
	for depth := 0; depth < 2; depth++ {
		if dir == "" || dir == "." {
			return
		}
		if !removeEmptyPinnedDir(handoffsRoot, dir) {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func memoryContentHashForHost(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}
