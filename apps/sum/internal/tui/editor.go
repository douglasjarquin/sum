package tui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
)

type editorTargetKind string

const (
	editorTargetComposer editorTargetKind = "composer"
	editorTargetMemory   editorTargetKind = "memory"
	editorTargetSkill    editorTargetKind = "skill"
)

type editorTarget struct {
	kind             editorTargetKind
	name             string
	root             string
	scope            string
	projectRoot      string
	expectedRevision int64
	expectedVersion  string
	original         string
}

type editorFinishedMsg struct {
	path   string
	target editorTarget
	err    error
}

func splitEditorCommand(text string) ([]string, bool) {
	var parts []string
	var buf strings.Builder
	var quote rune
	escaped := false
	started := false
	flush := func() {
		parts = append(parts, buf.String())
		buf.Reset()
		started = false
	}
	for _, r := range text {
		if escaped {
			buf.WriteRune(r)
			escaped = false
			started = true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote == 0 && (r == '\'' || r == '"') {
			quote = r
			started = true
			continue
		}
		if quote != 0 && r == quote {
			quote = 0
			continue
		}
		if quote == 0 && (r == ' ' || r == '\t') {
			if started {
				flush()
			}
			continue
		}
		buf.WriteRune(r)
		started = true
	}
	if escaped || quote != 0 {
		return nil, false
	}
	if started {
		flush()
	}
	return parts, len(parts) != 0 && parts[0] != ""
}

func editorCommandLine() (string, error) {
	value := strings.TrimSpace(os.Getenv("VISUAL"))
	if value == "" {
		value = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if value == "" {
		return "", errors.New("VISUAL or EDITOR is not configured")
	}
	return value, nil
}

func writeEditorDraft(draft string) (string, error) {
	file, err := os.CreateTemp("", "sum-tui-*.md")
	if err != nil {
		return "", err
	}
	path := file.Name()
	remove := true
	defer func() {
		if remove {
			_ = os.Remove(path)
		}
	}()
	if err = file.Chmod(0600); err != nil {
		file.Close()
		return "", err
	}
	if _, err = file.WriteString(draft); err != nil {
		file.Close()
		return "", err
	}
	if err = file.Sync(); err != nil {
		file.Close()
		return "", err
	}
	if err = file.Close(); err != nil {
		return "", err
	}
	remove = false
	return path, nil
}

func editorProcess(path string) (*exec.Cmd, error) {
	line, err := editorCommandLine()
	if err != nil {
		return nil, err
	}
	argv, ok := splitEditorCommand(line)
	if !ok {
		return nil, fmt.Errorf("VISUAL or EDITOR command %q is not valid quoting", line)
	}
	if _, err = exec.LookPath(argv[0]); err != nil {
		return nil, fmt.Errorf("editor binary %q is not executable: %w", argv[0], err)
	}
	args := append([]string{}, argv[1:]...)
	args = append(args, path)
	return exec.Command(argv[0], args...), nil
}

func openEditor(target editorTarget) (tea.Cmd, error) {
	path, err := writeEditorDraft(target.original)
	if err != nil {
		return nil, err
	}
	cmd, err := editorProcess(path)
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return editorFinishedMsg{path: path, target: target, err: err}
	}), nil
}

func readEditorDraft(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", errors.New("editor result is not UTF-8")
	}
	return string(data), nil
}
