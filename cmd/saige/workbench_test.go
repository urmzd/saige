package main

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/skills"
	"github.com/urmzd/humagen-sdk/agent/tui"
)

func TestWorkbenchCommands(t *testing.T) {
	ctx := context.Background()
	catalog, err := skills.NewCatalog(ctx, []skills.SkillSource{
		skills.NewFSSource("test", workbenchSkills, "workbench-skills"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if problems := catalog.Problems(); len(problems) > 0 {
		t.Fatalf("load bundled skills: %v", problems)
	}
	skillList, err := catalog.List(ctx, cliName)
	if err != nil {
		t.Fatal(err)
	}
	menu := terminalWorkbench{root: describeWorkbenchCommand(newRootCmd(ctx)), catalog: catalog, skills: skillList}

	for _, tt := range []struct {
		input string
		want  string
	}{
		{"/", "/evals "},
		{"/ag", "/agents "},
		{"/evals ", "/evals validate "},
		{"/evals run --dr", "/evals run --dry-run "},
		{"/knowledge graph ", "/knowledge graph neighbors "},
	} {
		if !slices.ContainsFunc(menu.suggest(tt.input), func(hint tui.CommandHint) bool {
			return hint.Input == tt.want
		}) {
			t.Errorf("%q did not suggest %q", tt.input, tt.want)
		}
	}

	guide, err := menu.resolve("/evals")
	if err != nil || !strings.Contains(guide.Output, "/evals validate PATH") || guide.Run != nil {
		t.Fatalf("guide = %+v, %v", guide, err)
	}
	ask, err := menu.resolve("/evals ask what's different?")
	if err != nil || !strings.Contains(ask.Prompt, "Use the evals skill. what's different?") || ask.Run != nil {
		t.Fatalf("ask = %+v, %v", ask, err)
	}
	command, err := menu.resolve(`/evals validate "path with spaces"`)
	if err != nil || command.Run == nil || command.Label != "evals validate" {
		t.Fatalf("command = %+v, %v", command, err)
	}
	handoff, err := menu.resolve("/approvals approve token")
	if err != nil || handoff.Terminal == nil {
		t.Fatalf("approval = %+v, %v", handoff, err)
	}
	protocol, err := menu.resolve("/acp")
	if err != nil || protocol.Run != nil || !strings.Contains(protocol.Output, "ACP client") {
		t.Fatalf("protocol = %+v, %v", protocol, err)
	}
	if _, err := menu.resolve("/evals typo"); err == nil {
		t.Error("unknown action resolved")
	}
}

func TestWorkbenchQuotingAndPipedHelp(t *testing.T) {
	got, err := splitCommand(`launch claude -- "a b" '$(version)' "" a\ b`)
	want := []string{"launch", "claude", "--", "a b", "$(version)", "", "a b"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, %v", got, err)
	}
	if _, err = splitCommand(`evals validate "unfinished`); err == nil {
		t.Error("unfinished quote accepted")
	}
	code, output := runCLI(t)
	if code != 0 || !strings.Contains(output, "Available Commands:") {
		t.Fatalf("non-terminal root = %d, %q", code, output)
	}
}
