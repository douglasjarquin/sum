package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"fmt"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"strings"
	"time"
)

type spacesResponse struct {
	names []string
	err   error
}
type selector struct {
	socket   string
	names    []string
	cursor   int
	selected string
	err      error
}

func (m selector) Init() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r, err := protocol.Call(ctx, m.socket, protocol.Request{Command: "list-spaces"})
		return spacesResponse{names: r.Spaces, err: err}
	}
}
func (m selector) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case spacesResponse:
		m.names = v.names
		m.err = v.err
	case tea.KeyPressMsg:
		switch v.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor+1 < len(m.names) {
				m.cursor++
			}
		case "enter":
			if len(m.names) > 0 {
				m.selected = m.names[m.cursor]
				return m, tea.Quit
			}
		}
	}
	return m, nil
}
func (m selector) View() tea.View {
	var b strings.Builder
	fmt.Fprintln(&b, "Select a space")
	if m.err != nil {
		fmt.Fprintln(&b, m.err)
	} else if len(m.names) == 0 {
		fmt.Fprintln(&b, "No spaces. Use sum tui --space NAME and send a message to create one.")
	}
	for i, name := range m.names {
		mark := "  "
		if i == m.cursor {
			mark = "> "
		}
		fmt.Fprintln(&b, mark+name)
	}
	fmt.Fprintln(&b, "↑/↓ select · Enter attach · Esc detach")
	return tea.NewView(b.String())
}
func Select(socket string) (string, error) {
	final, err := tea.NewProgram(selector{socket: socket}).Run()
	if err != nil {
		return "", err
	}
	m := final.(selector)
	if m.err != nil {
		return "", m.err
	}
	return m.selected, nil
}
