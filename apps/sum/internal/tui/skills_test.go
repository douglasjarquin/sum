package tui

import (
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"encoding/json"
	"fmt"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedTerminalInspectsConfiguredSkill(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# Review\nInspect the diff.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	data, err := json.Marshal(map[string]string{"name": "review", "root": root, "path": "SKILL.md", "scope": "space"})
	if err != nil {
		t.Fatal(err)
	}
	input := textinput.New()
	input.SetValue(fmt.Sprintf("/skill-add %s", data))
	m := model{socket: filepath.Join(dir, "host.sock"), outbox: filepath.Join(dir, "outbox"), space: "work", input: input}
	invoke := func(text string) {
		t.Helper()
		m.input.SetValue(text)
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = next.(model)
		if cmd == nil {
			t.Fatalf("no command for %s", text)
		}
		result := cmd().(response)
		if result.err != nil {
			t.Fatal(result.err)
		}
		next, _ = m.Update(result)
		m = next.(model)
	}
	project, err := json.Marshal(map[string]string{"name": "app", "root": root})
	if err != nil {
		t.Fatal(err)
	}
	invoke(fmt.Sprintf("/project-add %s", project))
	invoke(fmt.Sprintf("/skill-add %s", data))
	invoke("/skills")
	if len(m.skills) != 1 || m.skills[0].Name != "review" || m.skills[0].Scope != "space" {
		t.Fatalf("sources: %+v", m.skills)
	}
	invoke("/skill-read review")
	if m.skill == nil || m.skill.Content != "# Review\nInspect the diff.\n" || len(m.skill.Version) != 64 {
		t.Fatalf("skill: %+v", m.skill)
	}
}
