package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const artifactPreviewLimit = 64 * 1024

func localArtifactHost(artifactHost string) bool {
	if artifactHost == "local" || artifactHost == "localhost" {
		return true
	}
	hostname, err := os.Hostname()
	return err == nil && artifactHost == hostname
}

func artifactLocation(artifactHost string) string {
	if artifactHost == "" {
		return "unknown"
	}
	if localArtifactHost(artifactHost) {
		return "host_local"
	}
	return "remote_host"
}

func authorizedArtifactRoot(path string, roots []string) (string, string, error) {
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", err
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		resolvedRoot, rootErr := filepath.EvalSymlinks(root)
		if rootErr != nil {
			continue
		}
		resolvedRoot = filepath.Clean(resolvedRoot)
		if resolvedPath == resolvedRoot || strings.HasPrefix(resolvedPath, resolvedRoot+string(filepath.Separator)) {
			relative, relErr := filepath.Rel(resolvedRoot, resolvedPath)
			if relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				return resolvedRoot, relative, nil
			}
		}
	}
	return "", "", errors.New("artifact path is outside authorized project and runtime roots")
}

func previewLocalArtifact(path string, roots []string) (string, bool, int64, error) {
	if !filepath.IsAbs(path) {
		return "", false, 0, errors.New("artifact path must be absolute for host-side preview")
	}
	root, relative, err := authorizedArtifactRoot(filepath.Clean(path), roots)
	if err != nil {
		return "", false, 0, err
	}
	container, err := os.OpenRoot(root)
	if err != nil {
		return "", false, 0, err
	}
	defer container.Close()
	file, err := container.OpenFile(relative, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", false, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", false, 0, err
	}
	if !info.Mode().IsRegular() {
		return "", false, 0, errors.New("artifact is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, artifactPreviewLimit+1))
	if err != nil {
		return "", false, 0, err
	}
	truncated := len(data) > artifactPreviewLimit
	if truncated {
		end := 0
		valid := true
		for end < len(data) && end < artifactPreviewLimit {
			if !utf8.FullRune(data[end:]) {
				break
			}
			r, size := utf8.DecodeRune(data[end:])
			if r == utf8.RuneError && size == 1 {
				valid = false
				break
			}
			if end+size > artifactPreviewLimit {
				break
			}
			end += size
		}
		if !valid {
			return "", false, 0, errors.New("artifact preview is not UTF-8 text")
		}
		data = data[:end]
	} else if !utf8.Valid(data) {
		return "", false, 0, errors.New("artifact preview is not UTF-8 text")
	}
	return string(data), truncated, info.Size(), nil
}

func (h *Host) inspectResult(ctx context.Context, space string, id int64) (protocol.ResultInspection, error) {
	inspection := protocol.ResultInspection{}
	var result store.Result
	var err error
	if space == "" {
		result, err = h.store.InspectResult(ctx, id)
	} else {
		result, err = h.store.InspectResultInSpace(ctx, space, id)
	}
	if err != nil {
		return inspection, err
	}
	inspection.Result = result
	inspection.ArtifactLocation = artifactLocation(result.ArtifactHost)
	if result.TaskID != 0 {
		task, taskErr := h.store.InspectTask(ctx, space, result.TaskID, h.currentTime().UnixMilli())
		if taskErr != nil {
			return inspection, taskErr
		}
		inspection.Task = &task
	}
	if result.WorkIntentID != 0 {
		intent, intentErr := h.store.InspectWorkIntent(ctx, space, result.WorkIntentID, h.currentTime().UnixMilli())
		if intentErr != nil {
			return inspection, intentErr
		}
		inspection.WorkIntent = &intent
	}
	if result.AttemptID != 0 {
		attempt, attemptErr := h.store.InspectAttempt(ctx, result.AttemptID)
		if attemptErr != nil {
			return inspection, attemptErr
		}
		inspection.Attempt = &attempt
	}
	if result.ArtifactPath != "" {
		if inspection.ArtifactLocation != "host_local" {
			inspection.ArtifactPreviewError = "artifact resides on a remote or unknown host; not opened as a local path"
		} else {
			roots := []string{h.runtimeDir}
			if space != "" {
				projects, projectErr := h.store.Projects(ctx, space)
				if projectErr != nil {
					return inspection, projectErr
				}
				for _, project := range projects {
					roots = append(roots, project.Root)
				}
			}
			preview, truncated, artifactSize, previewErr := previewLocalArtifact(result.ArtifactPath, roots)
			inspection.ArtifactPreview = preview
			inspection.ArtifactPreviewTruncated = truncated
			inspection.ArtifactSizeBytes = artifactSize
			if previewErr != nil {
				inspection.ArtifactPreviewError = previewErr.Error()
			}
		}
	}
	return inspection, nil
}

func formatResultExport(inspection protocol.ResultInspection) string {
	result := inspection.Result
	var text strings.Builder
	fmt.Fprintf(&text, "sum-result-export-v1\n")
	fmt.Fprintf(&text, "id: %d\nkind: %s\nevidence_class: %s\nrevision: %d\norigin: %s\nproduced_by: %s\nproduced_at: %d\ncandidate_sha: %s\n", result.ID, result.Kind, result.EvidenceClass, result.Revision, result.Origin, result.ProducedBy, result.ProducedAt, result.CandidateSHA)
	fmt.Fprintf(&text, "task_id: %d\nattempt_id: %d\nwork_intent_id: %d\n", result.TaskID, result.AttemptID, result.WorkIntentID)
	if inspection.Task != nil {
		fmt.Fprintf(&text, "task_lifecycle: %s\ntask_activity: %s\ntask_title: %s\n", inspection.Task.Lifecycle, inspection.Task.Activity, inspection.Task.Title)
	}
	if inspection.Attempt != nil {
		fmt.Fprintf(&text, "thread_attempt_state: %s\nthread_attempt_outcome: %s\n", inspection.Attempt.State, inspection.Attempt.Outcome)
	}
	if inspection.WorkIntent != nil {
		fmt.Fprintf(&text, "worker_intent_state: %s\nworker_intent_outcome: %s\nworker_host: %s\nworker_workspace: %s\n", inspection.WorkIntent.State, inspection.WorkIntent.Outcome, inspection.WorkIntent.Host, inspection.WorkIntent.Workspace)
	}
	fmt.Fprintf(&text, "artifact_host: %s\nartifact_path: %s\nartifact_location: %s\n", result.ArtifactHost, result.ArtifactPath, inspection.ArtifactLocation)
	if result.ArtifactPath != "" && inspection.ArtifactLocation == "host_local" && inspection.ArtifactPreviewError == "" {
		fmt.Fprintf(&text, "artifact_size_bytes: %d\n", inspection.ArtifactSizeBytes)
	}
	fmt.Fprintf(&text, "checks:\n")
	for _, check := range result.Checks {
		fmt.Fprintf(&text, "- name: %s\n  command: %s\n  status: %s\n  summary: %s\n", check.Name, check.Command, check.Status, check.Summary)
	}
	fmt.Fprintf(&text, "source_refs:\n")
	for _, ref := range result.SourceRefs {
		fmt.Fprintf(&text, "- path: %s\n  line: %d\n  commit: %s\n  url: %s\n", ref.Path, ref.Line, ref.Commit, ref.URL)
	}
	if inspection.ArtifactPreviewError != "" {
		fmt.Fprintf(&text, "artifact_preview_error: %s\n", inspection.ArtifactPreviewError)
	}
	if inspection.ArtifactPreview != "" {
		fmt.Fprintf(&text, "artifact_preview_truncated: %t\nartifact_preview:\n%s\n", inspection.ArtifactPreviewTruncated, inspection.ArtifactPreview)
	}
	fmt.Fprintf(&text, "content:\n%s", result.Content)
	if result.Content != "" && !strings.HasSuffix(result.Content, "\n") {
		text.WriteByte('\n')
	}
	return text.String()
}

func exportResult(inspection protocol.ResultInspection) protocol.ResultExport {
	return protocol.ResultExport{Format: "sum-result-export-v1", ArtifactLocation: inspection.ArtifactLocation, Result: inspection.Result, Text: formatResultExport(inspection)}
}
