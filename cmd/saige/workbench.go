package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/skills"
	"github.com/urmzd/humagen-sdk/agent/tui"
	"github.com/urmzd/humagen-sdk/agent/types"
)

//go:embed workbench-skills/*/SKILL.md
var workbenchSkills embed.FS

const (
	workbenchHelpCommand = "help"
	workbenchCommandArg  = "command"
)

func runWorkbench(cmd *cobra.Command, _ []string) error {
	input, inputOK := cmd.InOrStdin().(*os.File)
	output, outputOK := cmd.OutOrStdout().(*os.File)
	if persistentFlagVars.isJSON() || !inputOK || !outputOK ||
		!term.IsTerminal(input.Fd()) || !term.IsTerminal(output.Fd()) {
		return cmd.Help()
	}
	ctx := cmd.Context()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	catalog, err := skills.NewCatalog(ctx, []skills.SkillSource{
		skills.NewFSSource("saige workbench", workbenchSkills, "workbench-skills"),
	})
	if err != nil {
		return err
	}
	if err := errors.Join(catalog.Problems()...); err != nil {
		return err
	}
	skillList, err := catalog.List(ctx, cliName)
	if err != nil {
		return err
	}
	menu := terminalWorkbench{root: describeWorkbenchCommand(cmd), catalog: catalog, skills: skillList, executable: executable}
	host := workbenchAgent{menu: &menu, flags: persistentFlagVars}
	defer host.close()

	runner := tui.Runner{
		Title:     "Saige",
		In:        input,
		Out:       output,
		OpenAgent: host.open,
		Commands:  &tui.CommandMenu{Suggest: menu.suggest, Resolve: menu.resolve},
	}
	return runner.Run(ctx, nil)
}

type workbenchAgent struct {
	menu  *terminalWorkbench
	flags *commonFlags

	mu      sync.Mutex
	closed  bool
	cleanup func()
}

func (w *workbenchAgent) open(ctx context.Context) (*agent.Agent, error) {
	bundle, err := resolveBundle(ctx, w.flags, false)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = bundle.Close(closeCtx)
	}
	a, err := agent.New(agent.Config{
		Name: cliName,
		SystemPrompt: *w.flags.system + "\nYou help the user manage Saige. Load the matching Saige skill and use saige_command_help to check command syntax. " +
			"Give the user a specific slash command to run locally. Ask for missing inputs. Never claim a command ran unless you have its result.",
		Tools: types.NewToolRegistry(workbenchHelpTool{w.menu.root}),
	}, agent.WithPreset(bundle), skills.WithSkills(w.menu.catalog, nil))
	if err != nil {
		cleanup()
		return nil, err
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || ctx.Err() != nil {
		cleanup()
		return nil, context.Canceled
	}
	if w.cleanup != nil {
		w.cleanup()
	}
	w.cleanup = cleanup
	return a, nil
}

func (w *workbenchAgent) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.cleanup != nil {
		w.cleanup()
		w.cleanup = nil
	}
}

type terminalWorkbench struct {
	root       *workbenchCommand
	catalog    skills.SkillCatalog
	skills     []skills.SkillMeta
	executable string
}

type workbenchCommand struct {
	name, usage, description string
	runnable                 bool
	children                 []*workbenchCommand
	flags                    []workbenchFlag
}

type workbenchFlag struct{ name, description string }

func describeWorkbenchCommand(cmd *cobra.Command) *workbenchCommand {
	node := &workbenchCommand{
		name: cmd.Name(), usage: cmd.UseLine(), description: cmd.Short, runnable: cmd.Runnable(),
	}
	for _, child := range cmd.Commands() {
		if child.IsAvailableCommand() {
			node.children = append(node.children, describeWorkbenchCommand(child))
		}
	}
	seen := make(map[string]bool)
	for _, flags := range []*pflag.FlagSet{cmd.LocalFlags(), cmd.InheritedFlags()} {
		flags.VisitAll(func(flag *pflag.Flag) {
			if !flag.Hidden && flag.Deprecated == "" && !seen[flag.Name] {
				node.flags = append(node.flags, workbenchFlag{flag.Name, flag.Usage})
				seen[flag.Name] = true
			}
		})
	}
	return node
}

func (c *workbenchCommand) match(words []string) (*workbenchCommand, int) {
	node := c
	for index, word := range words {
		var child *workbenchCommand
		for _, candidate := range node.children {
			if candidate.name == word {
				child = candidate
				break
			}
		}
		if child == nil {
			return node, index
		}
		node = child
	}
	return node, len(words)
}

func (w *terminalWorkbench) resolve(input string) (tui.CommandAction, error) {
	line := strings.TrimSpace(strings.TrimPrefix(input, "/"))
	name, remainder, _ := strings.Cut(line, " ")
	if request, ok := strings.CutPrefix(strings.TrimSpace(remainder), "ask "); ok {
		if skill, err := w.catalog.Load(context.Background(), cliName, name); err == nil {
			return tui.CommandAction{Prompt: "Use the " + skill.Name + " skill. " + strings.TrimSpace(request)}, nil
		}
	}
	args, err := splitCommand(line)
	if err != nil {
		return tui.CommandAction{}, err
	}
	if len(args) == 0 || args[0] == workbenchHelpCommand {
		output, err := w.help(args[min(1, len(args)):])
		return tui.CommandAction{Label: workbenchHelpCommand, Output: output}, err
	}

	node, matched := w.root.match(args)
	if matched == 0 || !node.runnable {
		if len(args) == 1 {
			if skill, err := w.catalog.Load(context.Background(), cliName, args[0]); err == nil {
				return tui.CommandAction{Label: skill.Name, Output: skill.Body + "\nTo ask about this workflow, type /" + skill.Name + " ask <request>."}, nil
			}
		}
		if matched > 0 && matched == len(args) {
			return tui.CommandAction{Label: strings.Join(args, " "), Output: node.help()}, nil
		}
		if matched == 0 || !requestsHelp(args[matched:]) {
			return tui.CommandAction{}, errors.New("unknown command. Type /help to list commands")
		}
	}

	label := strings.Join(args[:matched], " ")
	if label == "acp" && !requestsHelp(args[matched:]) {
		return tui.CommandAction{Label: label, Output: "Start saige acp from an ACP client. Type /acp --help for its flags."}, nil
	}
	newProcess := func(ctx context.Context) *exec.Cmd {
		// The terminal user supplies the arguments. Run this binary directly
		// so shell syntax stays literal and flags belong to a fresh process.
		process := exec.CommandContext(ctx, w.executable, args...) //nolint:gosec // fixed binary, explicit operator input
		process.Cancel = func() error {
			err := process.Process.Signal(os.Interrupt)
			if err != nil && !errors.Is(err, os.ErrProcessDone) {
				return process.Process.Kill()
			}
			return err
		}
		process.WaitDelay = 3 * time.Second
		return process
	}
	if (label == "launch" || label == "approvals approve") && !requestsHelp(args[matched:]) &&
		!hasOption(args[matched:], "--dry-run") && !hasOption(args[matched:], "--yes") {
		return tui.CommandAction{Label: label, Terminal: newProcess}, nil
	}
	return tui.CommandAction{Label: label, Run: func(ctx context.Context, output io.Writer) error {
		process := newProcess(ctx)
		process.Stdout, process.Stderr = output, output
		return process.Run()
	}}, nil
}

func requestsHelp(args []string) bool { return hasOption(args, "--help") || hasOption(args, "-h") }

func hasOption(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == name {
			return true
		}
	}
	return false
}

func (w *terminalWorkbench) help(args []string) (string, error) {
	node, matched := w.root.match(args)
	if matched != len(args) {
		return "", errors.New("unknown command. Type /help to list commands")
	}
	if len(args) > 0 {
		return node.help(), nil
	}
	var output strings.Builder
	output.WriteString("Commands\n  Type /<command> to run it. Type /<command> -- to complete flags.\n\nSkills\n")
	for _, skill := range w.skills {
		fmt.Fprintf(&output, "  /%-15s %s\n", skill.Name, skill.Description)
	}
	output.WriteString("\nCLI\n")
	for _, child := range node.children {
		fmt.Fprintf(&output, "  /%-15s %s\n", child.name, child.description)
	}
	output.WriteString("  /continue       Resume a stopped turn\n  /quit           Exit Saige")
	return output.String(), nil
}

func (c *workbenchCommand) help() string {
	var output strings.Builder
	fmt.Fprintln(&output, c.usage)
	fmt.Fprintln(&output, c.description)
	for _, child := range c.children {
		fmt.Fprintf(&output, "  %-15s %s\n", child.name, child.description)
	}
	for _, flag := range c.flags {
		fmt.Fprintf(&output, "  --%-17s %s\n", flag.name, flag.description)
	}
	return output.String()
}

func (w *terminalWorkbench) suggest(input string) []tui.CommandHint {
	words, err := splitCommand(strings.TrimPrefix(input, "/"))
	if err != nil {
		return nil
	}
	var prefix, replace string
	if len(words) > 0 && !strings.HasSuffix(input, " ") {
		prefix = words[len(words)-1]
		words = words[:len(words)-1]
	}
	replace = input[:strings.LastIndex(input, " ")+1]
	if replace == "" {
		replace = "/"
	}
	node, matched := w.root.match(words)
	var hints []tui.CommandHint
	add := func(name, description string) {
		if strings.HasPrefix(name, prefix) {
			hints = append(hints, tui.CommandHint{
				Input: replace + name + " ", Label: name, Description: description,
			})
		}
	}
	if !strings.HasPrefix(prefix, "-") && matched == len(words) {
		for _, child := range node.children {
			add(child.name, child.description)
		}
		if node == w.root {
			for _, skill := range w.skills {
				if _, count := node.match([]string{skill.Name}); count == 0 {
					add(skill.Name, skill.Description)
				}
			}
			add(workbenchHelpCommand, "List commands and skills")
			add("continue", "Resume a stopped turn")
			add("quit", "Exit Saige")
		}
	}
	if strings.HasPrefix(prefix, "-") && matched > 0 {
		for _, flag := range node.flags {
			if flag.name != workbenchHelpCommand {
				add("--"+flag.name, flag.description)
			}
		}
		add("--help", "Show command help")
	}
	if !strings.HasPrefix(prefix, "-") {
		sort.SliceStable(hints, func(i, j int) bool { return hints[i].Label < hints[j].Label })
	}
	return hints
}

// splitCommand accepts quoted arguments and backslash escapes without running a shell.
func splitCommand(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	var active, escaped bool
	for _, ch := range line {
		switch {
		case escaped:
			word.WriteRune(ch)
			escaped = false
		case ch == '\\' && quote != '\'':
			active, escaped = true, true
		case quote != 0:
			if quote == ch {
				quote = 0
			} else {
				word.WriteRune(ch)
			}
		case ch == '\'' || ch == '"':
			active, quote = true, ch
		case unicode.IsSpace(ch):
			if active {
				words = append(words, word.String())
				word.Reset()
				active = false
			}
		default:
			active = true
			word.WriteRune(ch)
		}
	}
	if quote != 0 || escaped {
		return nil, errors.New("close the quote or finish the escape")
	}
	if active {
		words = append(words, word.String())
	}
	return words, nil
}

type workbenchHelpTool struct{ root *workbenchCommand }

func (w workbenchHelpTool) Definition() types.ToolDef {
	return types.ToolDef{
		Name: "saige_command_help", Description: "Read usage and flags for a Saige command without running it.",
		Capability: types.ToolCapabilityRead,
		Parameters: types.ParameterSchema{
			Type: types.SchemaObject, Required: []string{workbenchCommandArg},
			Properties: map[string]types.PropertyDef{
				workbenchCommandArg: {Type: types.SchemaString, Description: "Command path without saige, such as evals run. Use an empty string for the command index."},
			},
		},
	}
}

func (w workbenchHelpTool) Execute(_ context.Context, args map[string]any) (string, error) {
	command, ok := args[workbenchCommandArg].(string)
	if !ok {
		return "", errors.New("command must be a string")
	}
	words := strings.Fields(command)
	node, matched := w.root.match(words)
	if matched != len(words) {
		return "", errors.New("unknown Saige command")
	}
	return node.help(), nil
}
