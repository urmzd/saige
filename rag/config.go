// Package rag provides a multi-modal RAG development kit with search pipeline.
package rag

import (
	"context"
	"fmt"
	"log/slog"

	agenttypes "github.com/urmzd/humagen-sdk/agent/types"

	"github.com/urmzd/humagen-sdk/rag/bm25retriever"
	"github.com/urmzd/humagen-sdk/rag/chunker"
	"github.com/urmzd/humagen-sdk/rag/contextassembler"
	"github.com/urmzd/humagen-sdk/rag/graphretriever"
	"github.com/urmzd/humagen-sdk/rag/hyde"
	"github.com/urmzd/humagen-sdk/rag/internal/pipeline"
	knowledgetypes "github.com/urmzd/humagen-sdk/rag/knowledge/types"
	"github.com/urmzd/humagen-sdk/rag/parentretriever"
	"github.com/urmzd/humagen-sdk/rag/reranker"
	ragtypes "github.com/urmzd/humagen-sdk/rag/types"
	"github.com/urmzd/humagen-sdk/rag/vectorretriever"
)

// Config holds configuration for creating a Pipeline.
type Config struct {
	Store            ragtypes.Store
	ContentExtractor ragtypes.ContentExtractor
	Chunker          ragtypes.Chunker
	Embedders        ragtypes.EmbedderRegistry
	Graph            knowledgetypes.Graph
	// GraphNamespace is the knowledge-graph group (tenant scope) that
	// ingested documents go into and that graph search is limited to. Empty
	// means the default group.
	GraphNamespace   string
	DedupBehavior    ragtypes.DedupBehavior
	StoreOriginals   bool
	Logger           *slog.Logger
	QueryTransformer ragtypes.QueryTransformer
	Retrievers       []ragtypes.Retriever
	Reranker         ragtypes.Reranker
	ContextAssembler ragtypes.ContextAssembler
	// Scope fixes the pipeline to one scope. See WithScope.
	Scope string
	// Fuser merges retriever lists. Nil means fusion.RRF. See WithFuser.
	Fuser ragtypes.Fuser
	// FusionK is the default rank constant. See WithFusionK.
	FusionK int
	// FusionWeights are the default per-retriever weights. See
	// WithFusionWeights.
	FusionWeights map[string]float64
	// Observer receives spans and metrics. See WithObserver.
	Observer ragtypes.Observer

	// Internal flags for convenience options.
	bm25Config        *bm25retriever.Config
	recursiveChunker  *chunker.Config
	semanticChunker   *chunker.SemanticConfig
	hydeConfig        *hydeConfig
	mmrLambda         float64
	crossEncoderScore reranker.Scorer
	parentContext     bool
	compressionLLM    ragtypes.LLM
	noChunker         bool
	noKeyword         bool
}

type hydeConfig struct {
	llm             ragtypes.LLM
	numHypothetical int
}

// Option configures a Pipeline.
type Option func(*Config)

// WithStore sets the document store.
func WithStore(s ragtypes.Store) Option {
	return func(c *Config) { c.Store = s }
}

// WithContentExtractor sets the content extractor.
func WithContentExtractor(ext ragtypes.ContentExtractor) Option {
	return func(c *Config) { c.ContentExtractor = ext }
}

// WithChunker sets the chunker.
func WithChunker(ch ragtypes.Chunker) Option {
	return func(c *Config) { c.Chunker = ch }
}

// WithEmbedders sets the embedder registry.
func WithEmbedders(reg ragtypes.EmbedderRegistry) Option {
	return func(c *Config) { c.Embedders = reg }
}

// WithGraph sets the knowledge graph. Ingested documents are enriched into
// the graph, a graph retriever is registered into the search fusion set, and
// document deletes remove the graph episodes derived from the document (when
// the graph implements ragtypes.GraphDocumentDeleter or
// ragtypes.GraphEpisodeDeleter). Do not also pass a
// graphretriever via WithRetrievers, or graph results will be fused twice.
func WithGraph(g knowledgetypes.Graph) Option {
	return func(c *Config) { c.Graph = g }
}

// WithGraphNamespace sets the knowledge-graph group that this pipeline's
// documents are ingested into and that the graph retriever searches. The
// host supplies it as the tenant scope; entities are deduplicated within it,
// so one entity named in several documents is a single node.
func WithGraphNamespace(ns string) Option {
	return func(c *Config) { c.GraphNamespace = ns }
}

// WithScope fixes the pipeline to one scope, such as a tenant. Documents
// ingested through it go into scope, searches see only scope, requests that
// name another scope fail with ragtypes.ErrScopeMismatch, and Lookup,
// Update, Delete, and Reconstruct treat documents of other scopes as
// missing. Deduplication matches only within the scope. When no graph
// namespace is set, the scope is also the knowledge-graph namespace.
//
// Without WithScope a pipeline serves every scope: each RawDocument names
// its own scope and each search names one with ragtypes.WithScope.
func WithScope(scope string) Option {
	return func(c *Config) { c.Scope = scope }
}

// WithFuser sets how the lists of several retrievers and queries are
// merged. The default is Reciprocal Rank Fusion (fusion.RRF); fusion.Weighted
// trusts some retrievers more than others.
func WithFuser(f ragtypes.Fuser) Option {
	return func(c *Config) { c.Fuser = f }
}

// WithFusionK sets the Reciprocal Rank Fusion constant for every search
// that does not set its own with ragtypes.WithFusionK. Smaller values favor
// the top hits of each retriever. Values <= 0 keep the fuser's own
// constant (60 by default).
func WithFusionK(k int) Option {
	return func(c *Config) {
		if k > 0 {
			c.FusionK = k
		}
	}
}

// WithFusionWeights sets per-retriever fusion weights for every search,
// keyed by retriever name, such as "vector", "bm25", and "graph". They work
// with any fuser that honors ragtypes.FuseOptions.Weights, as fusion.RRF and
// fusion.Weighted do, and override the fuser's own weights. A search's
// ragtypes.WithFusionWeights overrides them key by key. A weight <= 0 leaves
// the retriever out of fusion.
func WithFusionWeights(weights map[string]float64) Option {
	return func(c *Config) { c.FusionWeights = weights }
}

// WithObserver sets the receiver of the pipeline's spans and metrics. The
// rag/otel package adapts OpenTelemetry to it. The default records nothing.
func WithObserver(o ragtypes.Observer) Option {
	return func(c *Config) { c.Observer = o }
}

// WithDedupBehavior sets the deduplication behavior.
func WithDedupBehavior(b ragtypes.DedupBehavior) Option {
	return func(c *Config) { c.DedupBehavior = b }
}

// WithStoreOriginals enables storing original document bytes.
func WithStoreOriginals(b bool) Option {
	return func(c *Config) { c.StoreOriginals = b }
}

// WithLogger sets a custom logger.
func WithLogger(logger *slog.Logger) Option {
	return func(c *Config) { c.Logger = logger }
}

// WithQueryTransformer sets the query transformer for multi-query expansion.
func WithQueryTransformer(qt ragtypes.QueryTransformer) Option {
	return func(c *Config) { c.QueryTransformer = qt }
}

// WithRetrievers sets explicit retrievers for the search pipeline.
func WithRetrievers(retrievers ...ragtypes.Retriever) Option {
	return func(c *Config) { c.Retrievers = retrievers }
}

// WithReranker sets the reranker for search result reordering.
func WithReranker(r ragtypes.Reranker) Option {
	return func(c *Config) { c.Reranker = r }
}

// WithContextAssembler sets the context assembler for citation generation.
func WithContextAssembler(a ragtypes.ContextAssembler) Option {
	return func(c *Config) { c.ContextAssembler = a }
}

// WithBM25 adds a BM25 lexical retriever to the pipeline. If cfg is nil, defaults are used.
//
// When the store implements ragtypes.KeywordSearcher, as pgstore does with
// ParadeDB pg_search, the retriever searches through the store: the index
// lives with the data, survives restarts, and is shared by every process,
// and cfg is ignored because the store does its own scoring. A store
// decorator that does not implement KeywordSearcher itself is unwrapped
// through ragtypes.StoreUnwrapper to find it (see ragtypes.AsStore). Otherwise, as
// with memstore, the index lives in process memory and starts empty; over a
// persistent store without keyword search, call RebuildIndex after
// New so documents ingested by an earlier process are found.
func WithBM25(cfg *bm25retriever.Config) Option {
	return func(c *Config) {
		if cfg == nil {
			cfg = bm25retriever.DefaultConfig()
		}
		c.bm25Config = cfg
	}
}

// WithRecursiveChunker sets a recursive text chunker with the given token limits.
func WithRecursiveChunker(maxTokens, overlap int) Option {
	return func(c *Config) {
		c.recursiveChunker = &chunker.Config{
			MaxTokens:  maxTokens,
			Overlap:    overlap,
			Separators: []string{"\n\n", "\n", ". ", " "},
		}
	}
}

// WithoutChunker stores each section whole. By default a pipeline with
// embedders chunks with chunker.DefaultConfig (512 tokens, 50 overlap).
func WithoutChunker() Option {
	return func(c *Config) { c.noChunker = true }
}

// WithoutKeywordSearch keeps a pipeline vector-only. By default, when no
// retrievers are given and the store implements ragtypes.KeywordSearcher,
// keyword search is fused with vector search as if WithBM25 were set.
func WithoutKeywordSearch() Option {
	return func(c *Config) { c.noKeyword = true }
}

// WithSemanticChunker sets a semantic chunker that splits by embedding similarity.
// Requires Embedders to be set.
func WithSemanticChunker(threshold float64, minTokens, maxTokens int) Option {
	return func(c *Config) {
		c.semanticChunker = &chunker.SemanticConfig{
			Threshold: threshold,
			MinTokens: minTokens,
			MaxTokens: maxTokens,
		}
	}
}

// WithHyDE sets a HyDE query transformer that generates hypothetical documents via LLM.
func WithHyDE(llm ragtypes.LLM, numHypothetical int) Option {
	return func(c *Config) {
		c.hydeConfig = &hydeConfig{llm: llm, numHypothetical: numHypothetical}
	}
}

// WithMMR sets an MMR diversity reranker. Lambda controls relevance vs
// diversity (higher = more relevance). With WithCrossEncoder too, MMR runs
// after the cross-encoder, over its order.
func WithMMR(lambda float64) Option {
	return func(c *Config) { c.mmrLambda = lambda }
}

// WithCrossEncoder sets a cross-encoder reranker with the given scorer.
func WithCrossEncoder(scorer reranker.Scorer) Option {
	return func(c *Config) { c.crossEncoderScore = scorer }
}

// WithParentContext wraps each retriever to expand hits with full parent
// section text. The built-in chunkers put each chunk after a section's first
// in a section of its own, so on chunked text this expands nothing; use
// ragtypes.WithNeighborWindow to show the chunks around a hit instead.
func WithParentContext() Option {
	return func(c *Config) { c.parentContext = true }
}

// WithCompression sets a compressing context assembler that uses an LLM to extract relevant text.
func WithCompression(llm ragtypes.LLM) Option {
	return func(c *Config) { c.compressionLLM = llm }
}

// New creates a Pipeline from cfg and opts, which apply on top of it. A
// configuration without a store or a content extractor is an error wrapping
// agent/types.ErrInvalidConfig and ragtypes.ErrNoStore or
// ragtypes.ErrNoExtractor.
func New(cfg Config, opts ...Option) (ragtypes.Pipeline, error) {
	for _, o := range opts {
		o(&cfg)
	}

	if cfg.Store == nil {
		return nil, fmt.Errorf("%w: %w", agenttypes.ErrInvalidConfig, ragtypes.ErrNoStore)
	}
	if cfg.ContentExtractor == nil {
		return nil, fmt.Errorf("%w: %w", agenttypes.ErrInvalidConfig, ragtypes.ErrNoExtractor)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.GraphNamespace == "" {
		cfg.GraphNamespace = cfg.Scope
	}

	wireComponents(&cfg)
	retrievers := buildRetrievers(&cfg)

	return pipeline.New(pipeline.Config{
		Store:            cfg.Store,
		ContentExtractor: cfg.ContentExtractor,
		Chunker:          cfg.Chunker,
		Embedders:        cfg.Embedders,
		Graph:            cfg.Graph,
		GraphNamespace:   cfg.GraphNamespace,
		DedupBehavior:    cfg.DedupBehavior,
		StoreOriginals:   cfg.StoreOriginals,
		Logger:           cfg.Logger,
		QueryTransformer: cfg.QueryTransformer,
		Retrievers:       retrievers,
		Reranker:         cfg.Reranker,
		ContextAssembler: cfg.ContextAssembler,
		Scope:            cfg.Scope,
		Fuser:            cfg.Fuser,
		FusionK:          cfg.FusionK,
		FusionWeights:    cfg.FusionWeights,
		Observer:         cfg.Observer,
	}), nil
}

// wireComponents fills the chunker, query transformer, reranker and context
// assembler from the convenience options, leaving explicit ones in place.
func wireComponents(cfg *Config) {
	// Auto-wire chunker from convenience options. A pipeline that embeds
	// gets the recursive chunker by default (512 tokens, 50 overlap):
	// unchunked documents would be embedded whole and cut off at the
	// embedder's input limit.
	if cfg.Chunker == nil {
		switch {
		case cfg.semanticChunker != nil && cfg.Embedders != nil:
			cfg.Chunker = chunker.NewSemantic(cfg.Embedders, cfg.semanticChunker)
		case cfg.recursiveChunker != nil:
			cfg.Chunker = chunker.NewRecursive(cfg.recursiveChunker)
		case cfg.Embedders != nil && !cfg.noChunker:
			cfg.Chunker = chunker.NewRecursive(chunker.DefaultConfig())
		}
	}

	// Auto-wire query transformer from convenience options.
	if cfg.QueryTransformer == nil && cfg.hydeConfig != nil {
		cfg.QueryTransformer = hyde.New(hyde.Config{
			LLM:             cfg.hydeConfig.llm,
			NumHypothetical: cfg.hydeConfig.numHypothetical,
		})
	}

	// Auto-wire reranker from convenience options. With both, relevance
	// first, then diversity over the relevance order.
	if cfg.Reranker == nil {
		switch {
		case cfg.crossEncoderScore != nil && cfg.mmrLambda > 0:
			cfg.Reranker = reranker.Chain{
				reranker.NewCrossEncoder(cfg.crossEncoderScore),
				reranker.NewMMR(cfg.mmrLambda),
			}
		case cfg.crossEncoderScore != nil:
			cfg.Reranker = reranker.NewCrossEncoder(cfg.crossEncoderScore)
		case cfg.mmrLambda > 0:
			cfg.Reranker = reranker.NewMMR(cfg.mmrLambda)
		}
	}

	// Auto-wire context assembler from convenience options.
	if cfg.ContextAssembler == nil && cfg.compressionLLM != nil {
		cfg.ContextAssembler = contextassembler.NewCompressing(cfg.compressionLLM, 0)
	}
}

// buildRetrievers returns the retrievers a pipeline searches: the explicit
// ones, or a vector retriever when embedders are set, then keyword, graph and
// parent-context wiring from the options.
func buildRetrievers(cfg *Config) []ragtypes.Retriever {
	retrievers := cfg.Retrievers

	// Auto-create a VectorRetriever if no explicit retrievers but embedders are set.
	if len(retrievers) == 0 && cfg.Embedders != nil {
		retrievers = []ragtypes.Retriever{vectorretriever.New(cfg.Store, cfg.Embedders)}
	}

	// Hybrid by default: when the retrievers are automatic and the store
	// keeps a keyword index, exact terms (IDs, error codes, names) that
	// embeddings miss are searched lexically too.
	if cfg.bm25Config == nil && len(cfg.Retrievers) == 0 && !cfg.noKeyword {
		if _, ok := ragtypes.AsStore[ragtypes.KeywordSearcher](cfg.Store); ok {
			cfg.bm25Config = bm25retriever.DefaultConfig()
		}
	}

	// Add BM25 retriever if configured.
	if cfg.bm25Config != nil {
		if ks, ok := ragtypes.AsStore[ragtypes.KeywordSearcher](cfg.Store); ok {
			retrievers = append(retrievers, storeKeywordRetriever{ks})
		} else {
			retrievers = append(retrievers, bm25retriever.New(cfg.Store, cfg.bm25Config))
		}
	}

	// Add a graph retriever so WithGraph contributes to search fusion, not
	// just ingest-time enrichment.
	if cfg.Graph != nil {
		retrievers = append(retrievers, graphretriever.New(cfg.Graph, cfg.Store,
			graphretriever.WithGroupID(cfg.GraphNamespace)))
	}

	// Wrap retrievers with parent context if enabled.
	if cfg.parentContext {
		wrapped := make([]ragtypes.Retriever, len(retrievers))
		for i, r := range retrievers {
			wrapped[i] = parentretriever.New(r, cfg.Store)
		}
		retrievers = wrapped
	}
	return retrievers
}

// SyncSource reconciles src with pipe's store by source URI: new URIs are
// ingested, changed content replaces the URI's document in place, unchanged
// content is skipped, and with opts.Prune, URIs the source no longer returns
// are deleted, except URIs a ragtypes.FilteringSource reported as skipped.
// Pass the returned Cursor as opts.Since on the next call.
//
// It returns ragtypes.ErrSyncUnsupported when pipe does not implement
// ragtypes.SourceSyncer or its store does not implement
// ragtypes.SourceLister. See ragtypes.SourceSyncer for the error contract.
func SyncSource(ctx context.Context, pipe ragtypes.Pipeline, src ragtypes.Source, opts ragtypes.SyncOptions) (*ragtypes.SyncResult, error) {
	syncer, ok := pipe.(ragtypes.SourceSyncer)
	if !ok {
		return nil, ragtypes.ErrSyncUnsupported
	}
	return syncer.SyncSource(ctx, src, opts)
}

// RebuildIndex rebuilds every in-memory retriever index of pipe, such as the
// one added by WithBM25, from the pipeline's store. Call it once after
// creating a pipeline over a store that already holds documents. It is a
// no-op for a pipeline without such indexes, and it returns an error when
// the store cannot list its documents.
func RebuildIndex(ctx context.Context, pipe ragtypes.Pipeline) error {
	rebuilder, ok := pipe.(ragtypes.IndexRebuilder)
	if !ok {
		return nil
	}
	return rebuilder.RebuildIndex(ctx)
}

// storeKeywordRetriever runs BM25 search through a store that keeps its own
// keyword index. It reports the same name as bm25retriever so fusion
// weights keyed by "bm25" apply to either backend.
type storeKeywordRetriever struct {
	searcher ragtypes.KeywordSearcher
}

func (r storeKeywordRetriever) Retrieve(ctx context.Context, query string, opts *ragtypes.SearchOptions) ([]ragtypes.SearchHit, error) {
	return r.searcher.SearchByKeyword(ctx, query, opts)
}

func (storeKeywordRetriever) Name() string { return "bm25" }
