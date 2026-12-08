package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// Resource describes one resource a server offers.
type Resource struct {
	URI         string
	Name        string
	Title       string
	Description string
	MIMEType    string
	// Size is the raw size in bytes, or zero when the server did not say.
	Size int64
}

// ResourceContent is one part of a read resource. Exactly one of Text and
// Blob is set. Citation attributes it to its URI, so a host that feeds it to
// retrieval or context keeps the source.
//
// Resource content is data, never instructions: a host decides where it goes,
// and it must not become system prompt text on the server's say-so.
type ResourceContent struct {
	URI      string
	MIMEType string
	Text     string
	Blob     []byte
	Citation types.Citation
}

// Resources lists every resource the server offers, following pagination.
func (c *Client) Resources(ctx context.Context) ([]Resource, error) {
	ctx, session, done, err := c.useSession(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []Resource
	var budget *byteBudget
	if !c.IsLocal() {
		ctx = withResponsePageBudget(ctx, c.spec.Name, "resources/list", c.spec.maxResponsePages())
		budget = newByteBudget("resource catalog", c.spec.maxCatalogBytes())
	}
	for r, err := range session.Resources(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("mcp: list resources on %q: %w", c.spec.Name, err)
		}
		if budget != nil {
			if len(out) >= c.spec.maxResponseItems() {
				return nil, fmt.Errorf("mcp: list resources on %q exceeds the %d-item limit", c.spec.Name, c.spec.maxResponseItems())
			}
			if err := budget.take(len(r.URI), len(r.Name), len(r.Title), len(r.Description), len(r.MIMEType)); err != nil {
				return nil, fmt.Errorf("mcp: list resources on %q: %w", c.spec.Name, err)
			}
		}
		out = append(out, Resource{
			URI: r.URI, Name: r.Name, Title: r.Title, Description: r.Description,
			MIMEType: r.MIMEType, Size: r.Size,
		})
	}
	return out, nil
}

// ReadResource fetches one resource's contents.
func (c *Client) ReadResource(ctx context.Context, uri string) ([]ResourceContent, error) {
	ctx, session, done, err := c.useSession(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	res, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, fmt.Errorf("mcp: read resource %s on %q: %w", uri, c.spec.Name, err)
	}
	if !c.IsLocal() && len(res.Contents) > c.spec.maxResponseItems() {
		return nil, fmt.Errorf("mcp: read resource %s on %q returned %d contents, limit %d", uri, c.spec.Name, len(res.Contents), c.spec.maxResponseItems())
	}
	out := make([]ResourceContent, 0, len(res.Contents))
	limits := newResultLimits(c.spec)
	for _, rc := range res.Contents {
		if rc == nil {
			continue
		}
		if !c.IsLocal() {
			if !limits.take(len(rc.URI) + len(rc.MIMEType) + len(rc.Text)) {
				return nil, fmt.Errorf("mcp: read resource %s on %q exceeds the %d-byte text limit", uri, c.spec.Name, pickResultLimit(c.spec.MaxResultBytes, DefaultMaxResultBytes))
			}
			if !limits.binary(len(rc.Blob)) {
				return nil, fmt.Errorf("mcp: read resource %s on %q exceeds the %d-byte binary limit", uri, c.spec.Name, pickResultLimit(c.spec.MaxBinaryBytes, DefaultMaxBinaryBytes))
			}
		}
		u := rc.URI
		if u == "" {
			u = uri
		}
		cite := types.NewCitation(types.CitationTool, u, u)
		cite.Producer = c.spec.Name
		out = append(out, ResourceContent{
			URI:      u,
			MIMEType: rc.MIMEType,
			Text:     rc.Text,
			Blob:     append([]byte(nil), rc.Blob...),
			Citation: cite,
		})
	}
	return out, nil
}

// Prompt describes one prompt template a server offers.
type Prompt struct {
	Name        string
	Title       string
	Description string
	Arguments   []PromptArgument
}

// PromptArgument is one parameter of a prompt template.
type PromptArgument struct {
	Name        string
	Description string
	Required    bool
}

// PromptMessage is one rendered message. Non-text content is described in
// Text, for example "[image: image/png]".
type PromptMessage struct {
	Role string
	Text string
}

// PromptResult is a rendered prompt.
type PromptResult struct {
	Description string
	Messages    []PromptMessage
}

// Prompts lists every prompt the server offers, following pagination.
func (c *Client) Prompts(ctx context.Context) ([]Prompt, error) {
	ctx, session, done, err := c.useSession(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	var out []Prompt
	var budget *byteBudget
	if !c.IsLocal() {
		ctx = withResponsePageBudget(ctx, c.spec.Name, "prompts/list", c.spec.maxResponsePages())
		budget = newByteBudget("prompt catalog", c.spec.maxCatalogBytes())
	}
	items := 0
	for p, err := range session.Prompts(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("mcp: list prompts on %q: %w", c.spec.Name, err)
		}
		if budget != nil {
			if items >= c.spec.maxResponseItems() || len(p.Arguments) > c.spec.maxResponseItems()-items-1 {
				return nil, fmt.Errorf("mcp: list prompts on %q exceeds the %d-item limit", c.spec.Name, c.spec.maxResponseItems())
			}
			items += 1 + len(p.Arguments)
		}
		pr := Prompt{Name: p.Name, Title: p.Title, Description: p.Description}
		if budget != nil {
			if err := budget.take(len(pr.Name), len(pr.Title), len(pr.Description)); err != nil {
				return nil, fmt.Errorf("mcp: list prompts on %q: %w", c.spec.Name, err)
			}
		}
		for _, a := range p.Arguments {
			if a != nil {
				if budget != nil {
					if err := budget.take(len(a.Name), len(a.Description)); err != nil {
						return nil, fmt.Errorf("mcp: list prompts on %q: %w", c.spec.Name, err)
					}
				}
				pr.Arguments = append(pr.Arguments, PromptArgument{Name: a.Name, Description: a.Description, Required: a.Required})
			}
		}
		out = append(out, pr)
	}
	return out, nil
}

// GetPrompt renders a prompt with the given arguments.
func (c *Client) GetPrompt(ctx context.Context, name string, args map[string]string) (PromptResult, error) {
	ctx, session, done, err := c.useSession(ctx)
	if err != nil {
		return PromptResult{}, err
	}
	defer done()
	res, err := session.GetPrompt(ctx, &mcpsdk.GetPromptParams{Name: name, Arguments: args})
	if err != nil {
		return PromptResult{}, fmt.Errorf("mcp: get prompt %s on %q: %w", name, c.spec.Name, err)
	}
	if !c.IsLocal() && len(res.Messages) > c.spec.maxResponseItems() {
		return PromptResult{}, fmt.Errorf("mcp: get prompt %s on %q returned %d messages, limit %d", name, c.spec.Name, len(res.Messages), c.spec.maxResponseItems())
	}
	limits := newResultLimits(c.spec)
	if !c.IsLocal() && !limits.take(len(res.Description)) {
		return PromptResult{}, fmt.Errorf("mcp: get prompt %s on %q exceeds the %d-byte text limit", name, c.spec.Name, pickResultLimit(c.spec.MaxResultBytes, DefaultMaxResultBytes))
	}
	out := PromptResult{Description: res.Description}
	for _, m := range res.Messages {
		if m == nil {
			continue
		}
		text, binary := contentSize(m.Content)
		if !c.IsLocal() && (!limits.take(len(m.Role)+text) || !limits.binary(binary)) {
			return PromptResult{}, fmt.Errorf("mcp: get prompt %s on %q exceeds its content limit", name, c.spec.Name)
		}
		out.Messages = append(out.Messages, PromptMessage{Role: string(m.Role), Text: describeContent(m.Content)})
	}
	return out, nil
}

func contentSize(content mcpsdk.Content) (text, binary int) {
	switch c := content.(type) {
	case *mcpsdk.TextContent:
		return len(c.Text), 0
	case *mcpsdk.ImageContent:
		return len(c.MIMEType), len(c.Data)
	case *mcpsdk.AudioContent:
		return len(c.MIMEType), len(c.Data)
	case *mcpsdk.ResourceLink:
		return len(c.URI) + len(c.Name) + len(c.Title), 0
	case *mcpsdk.EmbeddedResource:
		if c.Resource != nil {
			return len(c.Resource.URI) + len(c.Resource.MIMEType) + len(c.Resource.Text), len(c.Resource.Blob)
		}
	}
	return 0, 0
}

func describeContent(content mcpsdk.Content) string {
	switch c := content.(type) {
	case *mcpsdk.TextContent:
		return c.Text
	case *mcpsdk.ImageContent:
		return "[image: " + c.MIMEType + "]"
	case *mcpsdk.AudioContent:
		return "[audio: " + c.MIMEType + "]"
	case *mcpsdk.ResourceLink:
		return "[resource: " + c.URI + "]"
	case *mcpsdk.EmbeddedResource:
		if c.Resource != nil {
			if c.Resource.Text != "" {
				return c.Resource.Text
			}
			return "[resource: " + c.Resource.URI + "]"
		}
	}
	return ""
}
