package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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

func knowledgeHandoffPath(runtimeDir string, taskID, intentID int64, digest string) string {
	return filepath.Join(runtimeDir, "artifacts", "knowledge", "task-"+strconv.FormatInt(taskID, 10), "intent-"+strconv.FormatInt(intentID, 10), digest+".json")
}

func writeImmutableFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		if err == nil {
			err = errors.New("knowledge artifact directory is not owner-only")
		}
		return err
	}
	temp, err := os.CreateTemp(dir, ".knowledge-*.tmp")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() {
		temp.Close()
		_ = os.Remove(tempName)
	}()
	if err = temp.Chmod(0600); err != nil {
		return err
	}
	if _, err = temp.Write(data); err != nil {
		return err
	}
	if err = temp.Sync(); err != nil {
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	if err = os.Link(tempName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			existing, readErr := os.ReadFile(path)
			if readErr == nil && string(existing) == string(data) {
				return nil
			}
			if readErr != nil {
				return readErr
			}
			return errors.New("immutable knowledge artifact conflicts with existing content")
		}
		return err
	}
	if directory, openErr := os.Open(dir); openErr == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}

func (h *Host) knowledgeHandoffArtifact(runtimeDir string, taskID, intentID int64, payload knowledgeHandoffPayload) (string, string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	encoded = append(encoded, byte('\n'))
	digestBytes := sha256.Sum256(encoded)
	digest := hex.EncodeToString(digestBytes[:])
	if runtimeDir == "" || !filepath.IsAbs(runtimeDir) {
		return "", "", errors.New("knowledge handoff requires an absolute runtime directory")
	}
	path := knowledgeHandoffPath(runtimeDir, taskID, intentID, digest)
	if err = writeImmutableFile(path, encoded); err != nil {
		return "", "", err
	}
	return digest, path, nil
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
	payload := knowledgeHandoffPayload{Schema: "sum-knowledge-handoff-v1", Space: space, TaskID: taskID, WorkIntentID: intentID, PreparedAt: preparedAt, Sources: sources}
	ref, path, err := h.knowledgeHandoffArtifact(h.runtimeDir, taskID, intentID, payload)
	if err != nil {
		return handoff, err
	}
	if err = h.store.RecordServedSnapshots(ctx, space, 0, taskID, intentID, sources, store.ServedSourceAvailable, ref, preparedAt); err != nil {
		return handoff, fmt.Errorf("record immutable knowledge handoff: %w", err)
	}
	handoff.Ref = ref
	handoff.Path = path
	handoff.Sources = sources
	return handoff, nil
}

func memoryContentHashForHost(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}
