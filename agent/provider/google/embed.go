package google

import (
	"context"
	"fmt"
	"net/http"

	"cloud.google.com/go/auth"

	"github.com/urmzd/humagen-sdk/agent/types"
	"golang.org/x/sync/errgroup"
	"google.golang.org/genai"
)

// Embedder implements types.Embedder using the official Google GenAI SDK.
type Embedder struct {
	client   *genai.Client
	model    string
	taskType string
	dims     int32
	backend  backend
}

// EmbedderOption configures an Embedder.
type EmbedderOption func(*Embedder)

// WithTaskType fixes the task type sent with every request, for example
// "SEMANTIC_SIMILARITY" or "CLUSTERING", in place of the one chosen from the
// context's embed purpose.
func WithTaskType(taskType string) EmbedderOption {
	return func(e *Embedder) { e.taskType = taskType }
}

// WithEmbedDimensions asks the model for vectors of n dimensions, which
// models with a variable output size accept (gemini-embedding-2 takes 128 to
// 3072 and returns 3072 by default). Zero keeps the model's default. Vectors
// of different sizes are not comparable: a store keeps the size it was built
// with.
func WithEmbedDimensions(n int) EmbedderOption {
	return func(e *Embedder) { e.dims = int32(n) } //nolint:gosec // a vector size, far below the int32 range
}

// WithEmbedHTTPClient sets the HTTP client the embedder's SDK client uses.
func WithEmbedHTTPClient(h *http.Client) EmbedderOption {
	return func(e *Embedder) { e.backend.httpClient = h }
}

// WithEmbedVertex targets Vertex AI instead of the Gemini Developer API, as
// WithVertex does for the adapter. apiKey may then be empty.
func WithEmbedVertex(project, location string) EmbedderOption {
	return func(e *Embedder) {
		e.backend.kind = genai.BackendVertexAI
		e.backend.project = project
		e.backend.location = location
	}
}

// WithEmbedCredentials sets the Google Cloud credentials Vertex requests
// carry, in place of Application Default Credentials.
func WithEmbedCredentials(c *auth.Credentials) EmbedderOption {
	return func(e *Embedder) { e.backend.credentials = c }
}

// NewEmbedder creates a new Google embedder. It targets the Gemini Developer
// API unless WithEmbedVertex selects Vertex AI. A missing model is an error
// wrapping types.ErrInvalidConfig.
func NewEmbedder(ctx context.Context, cfg Config, opts ...EmbedderOption) (*Embedder, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("%w: google: embedder Config.Model is required", types.ErrInvalidConfig)
	}
	e := &Embedder{model: string(cfg.Model), backend: backend{kind: genai.BackendGeminiAPI}}
	for _, o := range opts {
		o(e)
	}
	if e.backend.kind == genai.BackendVertexAI && (e.backend.project == "" || e.backend.location == "") {
		return nil, errVertexTarget
	}
	client, err := e.backend.newClient(ctx, cfg.APIKey)
	if err != nil {
		return nil, err
	}
	e.client = client
	return e, nil
}

// taskTypeFor picks the task type for a request: the fixed one when set,
// otherwise RETRIEVAL_QUERY or RETRIEVAL_DOCUMENT from the embed purpose
// carried by ctx (types.WithEmbedPurpose). An unstated purpose sends none, so
// the model's symmetric default applies.
func (e *Embedder) taskTypeFor(ctx context.Context) string {
	if e.taskType != "" {
		return e.taskType
	}
	switch types.EmbedPurposeFrom(ctx) {
	case types.PurposeQuery:
		return "RETRIEVAL_QUERY"
	case types.PurposeDocument:
		return "RETRIEVAL_DOCUMENT"
	}
	return ""
}

// Embed implements types.Embedder with parallel API calls. Failures are
// classified like chat errors, so a rate limit or an overload is transient
// to a retrying caller.
func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	embeddings := make([][]float32, len(texts))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(10)

	var cfg *genai.EmbedContentConfig
	if tt := e.taskTypeFor(ctx); tt != "" || e.dims > 0 {
		cfg = &genai.EmbedContentConfig{TaskType: tt}
		if e.dims > 0 {
			cfg.OutputDimensionality = &e.dims
		}
	}
	for i, text := range texts {
		g.Go(func() error {
			callCtx, sink := withRetryAfterSink(gctx)
			resp, err := e.client.Models.EmbedContent(callCtx, e.model, genai.Text(text), cfg)
			if err != nil {
				return classifyWithHeader(e.model, err, true, sink)
			}
			if len(resp.Embeddings) > 0 {
				embeddings[i] = resp.Embeddings[0].Values
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}
	return embeddings, nil
}
