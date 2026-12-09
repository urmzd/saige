package openai

import (
	"context"
	"fmt"

	"github.com/openai/openai-go/v3"
	"github.com/urmzd/humagen-sdk/agent/provider/workload"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// Embedder implements types.Embedder using the official OpenAI SDK.
type Embedder struct {
	client openai.Client
	model  openai.EmbeddingModel
	// federated is set when Identity authenticates the embedder.
	federated bool
	// The SDK owns exchange retries unless the caller disabled its retries.
	sdkOwnsExchangeRetries bool
}

// NewEmbedder creates a new OpenAI embedder. Unlike the chat adapter it keeps
// the SDK's built-in retries unless WithMaxRetries says otherwise; pass
// WithMaxRetries(0) when a retry decorator (embedderregistry.NewRetrying)
// wraps it, so attempts are not multiplied. When the SDK owns retries, the
// decorator returns a workload identity exchange failure after the SDK's
// attempts. Use this package's WithMaxRetries to select the retry owner for
// federated embeds.
//
// Embed sends all texts in one request, and the API limits how many inputs
// and tokens one request may carry. Wrap the embedder with
// embedderregistry.NewBatching to split large inputs. OpenAI embedding
// models are symmetric, so the embed purpose carried by the context does not
// change the request.
//
// A missing model is an error wrapping types.ErrInvalidConfig.
func NewEmbedder(cfg Config, opts ...Option) (*Embedder, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("%w: openai: embedder Config.Model is required", types.ErrInvalidConfig)
	}
	c := &config{}
	for _, o := range opts {
		o(c)
	}
	clientOpts, err := c.clientOptions(cfg, nil)
	if err != nil {
		return nil, err
	}
	return &Embedder{
		client:                 openai.NewClient(clientOpts...),
		model:                  openai.EmbeddingModel(cfg.Model),
		federated:              cfg.Identity != nil,
		sdkOwnsExchangeRetries: cfg.Identity != nil && (c.maxRetries == nil || *c.maxRetries > 0),
	}, nil
}

// Embed implements types.Embedder.
func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	resp, err := e.client.Embeddings.New(ctx, openai.EmbeddingNewParams{
		Input: openai.EmbeddingNewParamsInputUnion{
			OfArrayOfStrings: texts,
		},
		Model: e.model,
	})
	if err != nil {
		err = classifyOpenAIError(string(e.model), err, true, e.federated)
		if failure, ok := err.(*types.ProviderError); ok && e.sdkOwnsExchangeRetries {
			if exchange, ok := failure.Err.(*workload.Error); ok {
				failure.Err = &workload.RetriedExchangeError{Err: exchange}
			}
		}
		return nil, err
	}

	embeddings := make([][]float32, len(texts))
	for _, d := range resp.Data {
		if int(d.Index) < len(embeddings) {
			f32 := make([]float32, len(d.Embedding))
			for j, v := range d.Embedding {
				f32[j] = float32(v)
			}
			embeddings[d.Index] = f32
		}
	}
	return embeddings, nil
}
