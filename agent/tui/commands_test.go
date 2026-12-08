package tui

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
)

func TestLocalCommandRunsWithoutOpeningAgent(t *testing.T) {
	l := newLoop(t, nil)
	l.m.openAgent = func(context.Context) (*agent.Agent, error) {
		return nil, errors.New("unexpected model connection")
	}
	allowCompletion := make(chan struct{})
	defer close(allowCompletion)
	l.m.commands = &CommandMenu{
		Suggest: func(string) []CommandHint {
			return []CommandHint{{Input: "/evals validate ", Description: "Validate a manifest"}}
		},
		Resolve: func(input string) (CommandAction, error) {
			return CommandAction{Label: strings.TrimPrefix(input, "/"), Run: func(ctx context.Context, output io.Writer) error {
				_, _ = io.WriteString(output, "\x1b[31mfirst result\x1b[0m\n")
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-allowCompletion:
					return nil
				}
			}}, nil
		},
	}
	l.typeText("/evals")
	l.key(tea.KeyTab)
	if got := l.m.textInput.Value(); got != "/evals validate " {
		t.Fatalf("completed input = %q", got)
	}
	l.key(tea.KeyEnter)
	l.until("local output", func(m runnerModel) bool {
		return m.command != "" && strings.Contains(m.logView(), "first result")
	})
	if strings.Contains(l.m.logView(), "\x1b[31mfirst result") {
		t.Fatal("raw subprocess styling reached the transcript")
	}
	l.key(tea.KeyEsc)
	l.until("cancelled command", func(m runnerModel) bool {
		return m.command == "" && strings.Contains(m.logView(), "Cancelled")
	})
}

func TestWorkbenchOpensAgentForFirstPrompt(t *testing.T) {
	provider := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.TextResponse("first answer"), agenttest.TextResponse("second answer"),
	}}
	assistant, err := agent.New(agent.Config{Name: "saige", Provider: provider})
	if err != nil {
		t.Fatal(err)
	}
	l := newLoop(t, nil)
	calls := make(chan struct{}, 2)
	l.m.openAgent = func(context.Context) (*agent.Agent, error) {
		calls <- struct{}{}
		return assistant, nil
	}
	l.typeText("first prompt")
	l.key(tea.KeyEnter)
	l.until("first answer", func(m runnerModel) bool {
		return !m.running() && strings.Contains(m.logView(), "first answer")
	})
	l.typeText("second prompt")
	l.key(tea.KeyEnter)
	l.until("second answer", func(m runnerModel) bool {
		return !m.running() && strings.Contains(m.logView(), "second answer")
	})
	if len(calls) != 1 {
		t.Fatalf("initialized agent %d times", len(calls))
	}
}

func TestWorkbenchIgnoresAgentOpenedAfterCancel(t *testing.T) {
	assistant, err := agent.New(agent.Config{
		Name: "saige", Provider: &agenttest.ScriptedProvider{},
	})
	if err != nil {
		t.Fatal(err)
	}
	l := newLoop(t, nil)
	l.m.openAgent = func(context.Context) (*agent.Agent, error) { return assistant, nil }
	l.m.textInput.SetValue("cancel this turn")
	model, open := l.m.submit(agent.SubmitQueue)
	l.m = model.(runnerModel)
	result := open()
	l.key(tea.KeyEsc)
	l.send(result)
	if l.m.running() || l.m.agent != nil || !strings.Contains(l.m.logView(), "Cancelled") {
		t.Fatalf("opening a cancelled turn changed the session: %s", l.m.logView())
	}
}
