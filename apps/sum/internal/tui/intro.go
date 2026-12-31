package tui

import (
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// ErrCanceled reports that the operator left before the terminal UI opened.
var ErrCanceled = errors.New("canceled")

var introMark = []string{
	"███████ ██    ██ ███    ███",
	"██      ██    ██ ████  ████",
	"███████ ██    ██ ██ ████ ██",
	"     ██ ██    ██ ██  ██  ██",
	"███████  ██████  ██      ██",
}

const (
	introFrame = 33 * time.Millisecond
	// A column settles introSweep frames after the one before it started, and
	// shows passing figures for introBand frames before it settles.
	introSweep  = 1
	introBand   = 7
	introHold   = 10
	introDigits = "0123456789+"
)

var (
	introMarkWidth = lipgloss.Width(introMark[0])
	introFrames    = introMarkWidth*introSweep + introBand + introHold
	introSettled   = lipgloss.NewStyle().Bold(true)
	introPassing   = lipgloss.NewStyle().Faint(true)
)

type (
	introTick   struct{}
	introStatus string
	introReady  struct{ err error }
)

type intro struct {
	prepare       tea.Cmd
	frame         int
	width, height int
	status        string
	ready, skip   bool
	err           error
}

func introNextFrame() tea.Cmd {
	return tea.Tick(introFrame, func(time.Time) tea.Msg { return introTick{} })
}

func (m intro) Init() tea.Cmd { return tea.Batch(m.prepare, introNextFrame()) }

func (m intro) finished() bool {
	return m.err != nil || m.ready && (m.skip || m.frame >= introFrames)
}

func (m intro) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = v.Width, v.Height
	case introTick:
		m.frame++
		cmd = introNextFrame()
	case introStatus:
		m.status = string(v)
	case introReady:
		m.ready = true
		m.err = v.err
	case tea.KeyPressMsg:
		if key := v.String(); key == "ctrl+c" || key == "esc" {
			m.err = ErrCanceled
		} else {
			m.skip = true
		}
	}
	if m.finished() {
		return m, tea.Quit
	}
	return m, cmd
}

// introCell renders one cell of the mark: blank ahead of the sweep, a passing
// figure while the sweep crosses it, and the mark itself once it settles.
func introCell(row, column, frame int, final rune) string {
	settles := column*introSweep + introBand
	switch {
	case frame >= settles:
		if final == ' ' {
			return " "
		}
		return introSettled.Render(string(final))
	case frame >= settles-introBand:
		figure := introDigits[(row*31+column*17+frame*7)%len(introDigits)]
		return introPassing.Render(string(figure))
	default:
		return " "
	}
}

func (m intro) View() tea.View {
	frame := m.frame
	if m.skip {
		frame = introFrames
	}
	var lines []string
	if m.width == 0 || m.width >= introMarkWidth && m.height >= len(introMark)+2 {
		for row, text := range introMark {
			var line strings.Builder
			for column, final := range []rune(text) {
				line.WriteString(introCell(row, column, frame, final))
			}
			lines = append(lines, line.String())
		}
		lines = append(lines, "")
	}
	lines = append(lines, introPassing.Render(m.status))
	body := lipgloss.JoinVertical(lipgloss.Center, lines...)
	if m.width > 0 && m.height > 0 {
		body = lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, body)
	}
	view := tea.NewView(body)
	view.AltScreen = true
	return view
}

// Intro plays the opening animation while prepare readies the host, and
// returns once both are done. Any key skips the animation; Esc or Ctrl+C
// returns ErrCanceled without waiting for prepare.
func Intro(prepare func(status func(string)) error) error {
	var program *tea.Program
	program = tea.NewProgram(intro{prepare: func() tea.Msg {
		return introReady{err: prepare(func(status string) { program.Send(introStatus(status)) })}
	}})
	final, err := program.Run()
	if err != nil {
		return err
	}
	return final.(intro).err
}
