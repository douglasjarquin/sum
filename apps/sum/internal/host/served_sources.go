package host

import (
	"context"
	"path/filepath"
	"strings"
	"time"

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

func (h *Host) recordWorkerServedSources(ctx context.Context, space, sourceRoot string, taskID, intentID int64) error {
	projects, err := h.store.Projects(ctx, space)
	if err != nil {
		return err
	}
	projectRoot := projectRootForPath(ctx, projects, sourceRoot)
	memory, err := h.store.MemorySources(ctx, space, projectRoot)
	if err != nil {
		return err
	}
	skills, err := h.store.SkillSourcesForProject(ctx, space, projectRoot)
	if err != nil {
		return err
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
	readableSkills := skills[:0]
	for _, item := range skills {
		if skill, readErr := readSkill(item); readErr == nil {
			item.ContentHash = skill.Version
			readableSkills = append(readableSkills, item)
		}
	}
	return h.store.RecordServedSources(ctx, space, 0, taskID, intentID, memory, readableSkills, time.Now().UnixMilli())
}
