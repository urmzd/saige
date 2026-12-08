package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/urmzd/humagen-sdk/agent/provider/catalog"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// newModelsCmd surfaces the capability catalog. Without it the only way to
// learn that o3 rejects --temperature, or that gemini-2.5 sizes reasoning by
// token budget while gemini-3 sizes it by level, is to send the request and
// read the error.
func newModelsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "models [model]",
		Short: "List model capabilities, or inspect one model",
		Long: "Print the capability table: which flags each model family accepts.\n" +
			"With a model argument, resolve that model (against --provider) and print\n" +
			"its full capability surface, including whether it was recognised at all.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cf := persistentFlagVars
			// Install the merged catalog layers, so user rows show up.
			if _, err := cf.catalog(); err != nil {
				return err
			}
			if len(args) == 1 {
				return describeModel(cf.resolvedProvider(), args[0], cf.isJSON())
			}
			return listModels(cf.isJSON())
		},
	}
	return cmd
}

// capabilityRow is the JSON shape of one table row.
type capabilityRow struct {
	Provider                    string             `json:"provider"`
	Family                      string             `json:"family"`
	Reasoning                   string             `json:"reasoning"`
	ReasoningRequired           bool               `json:"reasoning_required"`
	ReasoningDefaultEnabled     bool               `json:"reasoning_default_enabled"`
	DefaultReasoningEffort      string             `json:"default_reasoning_effort,omitempty"`
	SamplingRequiresNoReasoning []types.Capability `json:"sampling_requires_no_reasoning,omitempty"`
	StructuredOut               string             `json:"structured_output"`
	Tools                       bool               `json:"tools"`
	Temperature                 bool               `json:"temperature"`
	ContextWindow               int                `json:"context_window,omitempty"`
	MaxOutputTokens             int                `json:"max_output_tokens,omitempty"`
	ServerTools                 []string           `json:"server_tools,omitempty"`
	Pricing                     string             `json:"pricing"`
	Revisions                   int                `json:"revisions"`
	Capabilities                []string           `json:"capabilities"`
}

func listModels(asJSON bool) error {
	var rows []capabilityRow
	for _, provider := range catalog.Providers() {
		families := catalog.Families(provider)
		slices.Sort(families)
		for _, family := range families {
			rows = append(rows, newRow(catalog.MustLookup(provider, family)))
		}
	}

	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(rows)
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PROVIDER\tFAMILY\tREASONING\tSCHEMA\tTOOLS\tTEMP\tCONTEXT\tSERVER TOOLS\tPRICING")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Provider, r.Family, r.Reasoning, dash(r.StructuredOut),
			yesNo(r.Tools), temperatureSummary(r), count(r.ContextWindow),
			dash(strings.Join(r.ServerTools, ",")), r.Pricing)
	}
	return w.Flush()
}

func describeModel(provider, model string, asJSON bool) error {
	caps, found := catalog.Lookup(types.ProviderName(provider), model)

	if asJSON {
		out := struct {
			capabilityRow
			Model                  string   `json:"model"`
			Known                  bool     `json:"known"`
			ReasoningEfforts       []string `json:"reasoning_efforts,omitempty"`
			MinReasoningBudget     int      `json:"min_reasoning_budget,omitempty"`
			MaxReasoningBudget     int      `json:"max_reasoning_budget,omitempty"`
			ZeroReasoningBudget    bool     `json:"zero_reasoning_budget"`
			DynamicReasoningBudget bool     `json:"dynamic_reasoning_budget"`
			Notes                  []string `json:"notes,omitempty"`
		}{newRow(caps), model, found, caps.ReasoningEfforts, caps.MinReasoningBudget, caps.MaxReasoningBudget, caps.ZeroReasoningBudget, caps.DynamicReasoningBudget, caps.Notes}
		return json.NewEncoder(os.Stdout).Encode(out)
	}

	fmt.Printf("%s / %s\n", provider, model)
	if !found && caps.Family != "" {
		fmt.Printf("  inferred from family %s: not an exact model declaration.\n", caps.Family)
		fmt.Println("  Register the exact model before treating these capabilities as verified.")
	} else if !found {
		fmt.Printf("  not in the catalog: showing the conservative %s baseline.\n", provider)
		fmt.Println("  Treat every capability below as unverified for this model.")
	} else {
		fmt.Printf("  family: %s\n", caps.Family)
	}
	fmt.Printf("  reasoning: %s (required: %s)\n", reasoningSummary(caps), yesNo(caps.ReasoningRequired))
	if len(caps.ReasoningEfforts) > 0 {
		fmt.Printf("  reasoning efforts: %s (default: %s)\n", strings.Join(caps.ReasoningEfforts, ", "), dash(caps.DefaultReasoningEffort))
	}
	if caps.Supports(types.CapReasoningBudget) {
		fmt.Printf("  reasoning budget: min %d, max %s; zero: %s, dynamic (-1): %s\n", caps.MinReasoningBudget, count(caps.MaxReasoningBudget), yesNo(caps.ZeroReasoningBudget), yesNo(caps.DynamicReasoningBudget))
	}
	if len(caps.SamplingRequiresNoReasoning) > 0 {
		fmt.Printf("  require reasoning off: %v\n", caps.SamplingRequiresNoReasoning)
	}
	fmt.Printf("  structured output: %s\n", dash(string(caps.StructuredOutput)))
	if caps.ContextWindow > 0 {
		fmt.Printf("  context window: %d tokens\n", caps.ContextWindow)
	}
	if caps.MaxOutputTokens > 0 {
		fmt.Printf("  max output: %d tokens\n", caps.MaxOutputTokens)
	}
	if media := mediaList(caps); media != "" {
		fmt.Printf("  native media: %s\n", media)
	}
	if o := caps.Offering; o != nil {
		fmt.Printf("  offering: %s\n", dash(o.ID))
		if in := modalitySummary(*o); len(in) > 0 {
			fmt.Printf("  input modalities: %s\n", strings.Join(in, ", "))
		}
		if len(o.Tiers) > 0 {
			fmt.Printf("  service tiers: standard, %s\n", joinNames(slices.Sorted(maps.Keys(o.Tiers))))
		}
	}
	fmt.Printf("  pricing: %s\n", caps.Pricing.Describe())
	if len(caps.ServerTools) > 0 {
		kinds := make([]string, 0, len(caps.ServerTools))
		for _, k := range caps.ServerTools {
			kinds = append(kinds, string(k))
		}
		fmt.Printf("  server tools: %s\n", strings.Join(kinds, ", "))
	}
	if found {
		fmt.Printf("  registry revisions: %d\n", catalog.Revisions(types.ProviderName(provider), types.ModelID(caps.Family)))
	}
	fmt.Printf("  flags: %s\n", strings.Join(capNames(caps), ", "))
	for _, n := range caps.Notes {
		fmt.Printf("  note: %s\n", n)
	}
	return nil
}

func newRow(caps types.ModelCapabilities) capabilityRow {
	serverTools := make([]string, 0, len(caps.ServerTools))
	for _, k := range caps.ServerTools {
		serverTools = append(serverTools, string(k))
	}
	revisions := 0
	if caps.Family != "" {
		revisions = catalog.Revisions(types.ProviderName(caps.Provider), types.ModelID(caps.Family))
	}
	return capabilityRow{
		Provider:                    caps.Provider,
		Family:                      caps.Family,
		ServerTools:                 serverTools,
		Pricing:                     caps.Pricing.Describe(),
		Revisions:                   revisions,
		Reasoning:                   reasoningSummary(caps),
		ReasoningRequired:           caps.ReasoningRequired,
		ReasoningDefaultEnabled:     caps.ReasoningActive(types.RequestOptions{}),
		DefaultReasoningEffort:      caps.DefaultReasoningEffort,
		SamplingRequiresNoReasoning: caps.SamplingRequiresNoReasoning,
		StructuredOut:               string(caps.StructuredOutput),
		Tools:                       caps.Supports(types.CapTools),
		Temperature:                 caps.Supports(types.CapTemperature),
		ContextWindow:               caps.ContextWindow,
		MaxOutputTokens:             caps.MaxOutputTokens,
		Capabilities:                capNames(caps),
	}
}

// reasoningSummary names how reasoning is sized, not merely whether it exists:
// "yes" would hide the difference between a token budget and an effort enum,
// which is exactly the difference that breaks a shared config.
func reasoningSummary(caps types.ModelCapabilities) string {
	if !caps.Supports(types.CapReasoning) {
		return "no"
	}
	switch {
	case caps.Supports(types.CapReasoningBudget):
		return "budget"
	case caps.Supports(types.CapReasoningEffort):
		return "effort"
	case caps.Supports(types.CapReasoningToggle):
		return "toggle"
	default:
		return "fixed"
	}
}

func capNames(caps types.ModelCapabilities) []string {
	list := caps.List()
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = string(c)
	}
	return out
}

func mediaList(caps types.ModelCapabilities) string {
	var out []string
	for mt, ok := range caps.Media.NativeTypes {
		if ok {
			out = append(out, string(mt))
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func count(n int) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprintf("%d", n)
}

func temperatureSummary(r capabilityRow) string {
	if !r.Temperature {
		return "no"
	}
	for _, c := range r.SamplingRequiresNoReasoning {
		if c == types.CapTemperature {
			return "reasoning=off"
		}
	}
	return "yes"
}
