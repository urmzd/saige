package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"unicode"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	terminalANSI "github.com/charmbracelet/x/ansi"
	agentsdk "github.com/urmzd/saige/agent"
)

// CommandMenu suggests and resolves explicit slash input locally.
type CommandMenu struct {
	Suggest func(input string) []CommandHint
	Resolve func(input string) (CommandAction, error)
}

// CommandHint describes one item in the slash menu.
type CommandHint struct {
	Input       string // full replacement, including the leading slash
	Label       string // optional shorter label for the replacement
	Description string
}

// CommandAction is the local result of resolving a slash command.
type CommandAction struct {
	Label    string // safe to show in the transcript, without argument values
	Output   string
	Prompt   string
	Run      func(context.Context, io.Writer) error
	Terminal func(context.Context) *exec.Cmd
}

type agentOpened struct {
	agent *agentsdk.Agent
	text  string
	err   error
}

type commandDone struct{ err error }
type commandChunk struct {
	text string
	err  error
}
type commandOutput struct {
	chunk commandChunk
	next  <-chan commandChunk
	done  bool
}

func (m runnerModel) suggestions() []CommandHint {
	if m.commands == nil || m.commands.Suggest == nil || m.menuHidden ||
		m.running() || m.command != "" || m.filtering || !strings.HasPrefix(m.textInput.Value(), "/") {
		return nil
	}
	return m.commands.Suggest(m.textInput.Value())
}

func (m runnerModel) handleMenu(key string) (runnerModel, bool) {
	items := m.suggestions()
	if len(items) == 0 {
		return m, false
	}
	switch key {
	case "up":
		m.menuIndex = (m.menuIndex + len(items) - 1) % len(items)
	case keyDown:
		m.menuIndex = (m.menuIndex + 1) % len(items)
	case "tab":
		m.textInput.SetValue(items[min(m.menuIndex, len(items)-1)].Input)
		m.textInput.CursorEnd()
		m.menuIndex = 0
	case keyEsc:
		m.menuHidden = true
	default:
		return m, false
	}
	return m, true
}

func (m runnerModel) menuView(width int) []string {
	items := m.suggestions()
	if len(items) == 0 {
		return nil
	}
	selected := min(m.menuIndex, len(items)-1)
	limit := min(len(items), min(6, max(m.height/3, 2)))
	start := max(selected-limit+1, 0)
	lines := make([]string, 0, limit+1)
	for i, item := range items[start : start+limit] {
		label := item.Label
		if label == "" {
			label = strings.TrimSpace(item.Input)
		}
		prefix := "  "
		if start+i == selected {
			prefix = "› "
		}
		line := prefix + label + "  " + item.Description
		line = truncateRunes(line, width)
		if start+i == selected {
			line = promptStyle.Render(line)
		}
		lines = append(lines, line)
	}
	return append(lines, usageStyle.Render("  ↑↓ select · Tab complete"))
}

func (m runnerModel) startAgent(text string) (tea.Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(m.ctx)
	m.command, m.cancelCommand = "Connecting to model", cancel
	m.refresh()
	return m, func() tea.Msg {
		a, err := m.openAgent(ctx)
		if err == nil {
			err = ctx.Err()
		}
		return agentOpened{agent: a, text: text, err: err}
	}
}

func (m runnerModel) submitCommand(text string) (tea.Model, tea.Cmd) {
	m.menuIndex, m.menuHidden = 0, false
	if m.running() {
		m.textInput.SetValue(text)
		m.notice = "Wait for the active turn before running a command."
		m.refresh()
		return m, nil
	}
	action, err := m.commands.Resolve(text)
	if err != nil {
		m.act.addNotice(activityError, err.Error())
		m.refresh()
		return m, nil
	}
	if action.Prompt != "" {
		return m.startRun(action.Prompt)
	}
	m.act.addUser("/"+action.Label, false)
	switch {
	case action.Terminal != nil:
		m.command = action.Label
		m.refresh()
		return m, tea.ExecProcess(action.Terminal(m.ctx), func(err error) tea.Msg {
			return commandDone{err}
		})
	case action.Run != nil:
		ctx, cancel := context.WithCancel(m.ctx)
		m.command, m.cancelCommand = action.Label, cancel
		m.act.addNotice(activityCommand, "")
		ch := make(chan commandChunk, 8)
		go func() {
			defer close(ch)
			writer := &commandWriter{ctx: ctx, ch: ch, remaining: maxCommandBytes}
			err := action.Run(ctx, writer)
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			select {
			case ch <- commandChunk{err: err}:
			case <-m.ctx.Done():
			}
		}()
		m.refresh()
		return m, readCommand(ch)
	default:
		m.act.addNotice(activityCommand, action.Output)
		m.refresh()
		return m, textinput.Blink
	}
}

func readCommand(ch <-chan commandChunk) tea.Cmd {
	return func() tea.Msg {
		chunk, ok := <-ch
		return commandOutput{chunk: chunk, next: ch, done: !ok || chunk.text == ""}
	}
}

func (m runnerModel) handleCommandOutput(msg commandOutput) (tea.Model, tea.Cmd) {
	entry := &m.act.entries[len(m.act.entries)-1]
	if msg.done {
		if msg.chunk.err == nil && entry.text == "" {
			entry.text = "Completed."
		}
		m.endCommand(msg.chunk.err)
		m.refresh()
		return m, nil
	}
	entry.text += msg.chunk.text
	m.refresh()
	return m, readCommand(msg.next)
}

func (m *runnerModel) endCommand(err error) {
	if m.cancelCommand != nil {
		m.cancelCommand()
		m.cancelCommand = nil
	}
	m.command, m.notice = "", ""
	if errors.Is(err, context.Canceled) {
		m.act.addNotice(activityStopped, "Cancelled")
	} else if err != nil {
		m.act.addNotice(activityError, plainCommandOutput(err.Error()))
	}
}

const maxCommandBytes = 64 << 10

type commandWriter struct {
	ctx       context.Context
	ch        chan<- commandChunk
	remaining int
	truncated bool
}

func (w *commandWriter) Write(data []byte) (int, error) {
	if len(data) == 0 || w.truncated {
		return len(data), nil
	}
	size := min(w.remaining, len(data))
	text := string(data[:size])
	w.remaining -= size
	if size < len(data) {
		w.truncated = true
		text += fmt.Sprintf("\nOutput limited to %d KiB.\n", maxCommandBytes>>10)
	}
	select {
	case w.ch <- commandChunk{text: text}:
		return len(data), nil
	case <-w.ctx.Done():
		return 0, w.ctx.Err()
	}
}

func plainCommandOutput(text string) string {
	return strings.TrimRight(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, terminalANSI.Strip(text)), "\n")
}
