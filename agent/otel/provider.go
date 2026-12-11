// Package otel provides OpenTelemetry tracing integration for HUMAGEN agents.
// Import this package only if you want tracing: it is fully opt-in.
package otel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/urmzd/humagen-sdk/agent/provider/wrapper"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// TracedProvider wraps a Provider and emits OTel spans for Stream calls.
type TracedProvider struct {
	wrapper.Base
	tracer trace.Tracer
	opts   providerOptions
}

// ProviderOption configures a TracedProvider.
type ProviderOption func(*providerOptions)

type providerOptions struct {
	metrics  *Metrics
	redactor func(string) string
}

// WithProviderMetrics records the time to first chunk of every traced call on
// m. Without it the value is only set as a span attribute.
func WithProviderMetrics(m *Metrics) ProviderOption {
	return func(o *providerOptions) { o.metrics = m }
}

// WithProviderRedactor scrubs error messages before they are written to a
// span. See Config.Redactor.
func WithProviderRedactor(redact func(string) string) ProviderOption {
	return func(o *providerOptions) { o.redactor = redact }
}

// NewTracedProvider wraps a provider with tracing. A nil inner provider or
// tracer is an error wrapping types.ErrInvalidConfig.
func NewTracedProvider(inner types.Provider, tracer trace.Tracer, opts ...ProviderOption) (*TracedProvider, error) {
	if inner == nil || tracer == nil {
		return nil, fmt.Errorf("%w: otel: a traced provider needs a provider and a tracer", types.ErrInvalidConfig)
	}
	p := &TracedProvider{tracer: tracer}
	for _, opt := range opts {
		opt(&p.opts)
	}
	p.Base = wrapper.NewBase(inner, p.rewrap)
	return p, nil
}

// rewrap keeps tracing attached around another inner provider, so a model
// switch or a new session stays traced.
func (p *TracedProvider) rewrap(inner types.Provider) types.Provider {
	c := *p
	c.Base = wrapper.NewBase(inner, c.rewrap)
	return &c
}

// vendor names the provider for gen_ai.provider.name and metrics: the
// adapter beneath any decorators ("openai", not "retry(openai)"). A router
// or split names itself here; the serving route replaces it when the
// stream reports one.
func (p *TracedProvider) vendor() string {
	return wrapper.InnermostName(p.Inner)
}

// spanName builds the OTel GenAI span name: "{operation} {model}".
func spanName(operation, model string) string {
	if model == "" {
		return operation
	}
	return fmt.Sprintf("%s %s", operation, model)
}

// startChat opens a chat span with the request attributes shared by both
// streaming entry points.
func (p *TracedProvider) startChat(ctx context.Context, extra ...attribute.KeyValue) (context.Context, trace.Span) {
	model := types.ProviderModel(p.Inner)
	attrs := append([]attribute.KeyValue{
		attribute.String("gen_ai.operation.name", "chat"),
		attribute.String("gen_ai.provider.name", p.vendor()),
	}, extra...)
	if model != "" {
		attrs = append(attrs, attribute.String("gen_ai.request.model", model))
	}
	return p.tracer.Start(ctx, spanName("chat", model),
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
}

// Stream starts a span around the provider call and wraps the delta
// channel. The controls that GenAI conventions name are recorded as request
// attributes. A schema or options the inner provider cannot receive fail the
// call with an error matching types.ErrSchemaUnsupported or
// types.ErrOptionsUnsupported (and so ErrInvalidModelConfig) instead of
// being dropped; a fallback chain then tries its next member.
func (p *TracedProvider) Stream(ctx context.Context, req types.Request) (<-chan types.Delta, error) {
	if req.Schema != nil && !types.AcceptsSchema(p.Inner) {
		return nil, p.unsupported(types.ErrSchemaUnsupported)
	}
	// The clock starts before the inner call so connection setup and response
	// headers count toward the time to first chunk.
	start := time.Now()
	var attrs []attribute.KeyValue
	if req.Options != nil {
		attrs = p.localDials(req.Options, req.Tools)
		if attrs == nil {
			attrs = requestAttributes(*req.Options)
		}
	} else if req.Schema == nil {
		attrs = p.localDials(nil, req.Tools)
	}
	if req.Schema != nil {
		attrs = append(attrs, attribute.String("gen_ai.output.type", "json"))
	}
	ctx, span := p.startChat(ctx, attrs...)

	if req.Options != nil && !types.AcceptsOptions(p.Inner) {
		err := p.unsupported(types.ErrOptionsUnsupported)
		recordSpanError(span, err, p.opts.redactor)
		span.End()
		return nil, err
	}

	ch, err := p.Inner.Stream(ctx, req)
	if err != nil {
		recordSpanError(span, err, p.opts.redactor)
		span.End()
		return nil, err
	}

	return p.wrapDeltaChannel(ctx, ch, span, start), nil
}

// unsupported builds the permanent error for a request the inner provider
// cannot serve. It never reached the network.
func (p *TracedProvider) unsupported(sentinel error) error {
	return &types.ProviderError{
		Provider: p.Name(),
		Model:    p.Model(),
		Kind:     types.ErrorKindPermanent,
		Err:      fmt.Errorf("%w (provider %q)", sentinel, p.Name()),
	}
}

// requestAttributes renders the request options GenAI conventions define.
// Unset options are omitted.
func requestAttributes(o types.RequestOptions) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	float := func(key string, v *float64) {
		if v != nil {
			attrs = append(attrs, attribute.Float64(key, *v))
		}
	}
	integer := func(key string, v *int64) {
		if v != nil {
			attrs = append(attrs, attribute.Int64(key, *v))
		}
	}
	float("gen_ai.request.temperature", o.Temperature)
	float("gen_ai.request.top_p", o.TopP)
	float("gen_ai.request.top_k", o.TopK)
	float("gen_ai.request.frequency_penalty", o.FrequencyPenalty)
	float("gen_ai.request.presence_penalty", o.PresencePenalty)
	integer("gen_ai.request.seed", o.Seed)
	integer("gen_ai.request.max_tokens", o.MaxOutputTokens)
	if len(o.StopSequences) > 0 {
		attrs = append(attrs, attribute.StringSlice("gen_ai.request.stop_sequences", o.StopSequences))
	}
	if o.ToolChoice != nil && o.ToolChoice.Mode != "" {
		attrs = append(attrs, attribute.String("humagen.request.tool_choice", string(o.ToolChoice.Mode)))
		if o.ToolChoice.Name != "" {
			attrs = append(attrs, attribute.String("humagen.request.tool_choice.name", o.ToolChoice.Name))
		}
	}
	return attrs
}

// wrapDeltaChannel forwards the inner channel and ends the span when it
// closes.
//
// Usage is merged across deltas and written once at the end. Providers report
// usage in parts (prompt and cache counts first, completion counts last), and
// span attributes are last-write-wins, so setting them per delta would keep
// only the final part.
func (p *TracedProvider) wrapDeltaChannel(ctx context.Context, in <-chan types.Delta, span trace.Span, start time.Time) <-chan types.Delta {
	out := make(chan types.Delta, cap(in))
	go func() {
		defer close(out)

		var (
			usage     types.UsageDelta
			sawUsage  bool
			firstSeen bool
			route     types.RouteDelta
			sawRoute  bool
			conv      *types.ConversionReport
		)
		defer func() {
			if sawUsage {
				span.SetAttributes(usageAttributes(usage)...)
			}
			if sawRoute {
				span.SetAttributes(routeAttributes(route)...)
				// The span started with what the wrapped provider reports,
				// which for a router is "router" and a profile ID. The
				// serving route names the vendor and model actually used.
				if route.Provider != "" {
					span.SetAttributes(attribute.String("gen_ai.provider.name", route.Provider))
				}
				if route.Model != "" {
					span.SetAttributes(attribute.String("gen_ai.request.model", route.Model))
				}
				if route.Options != nil {
					// The serving attempt's effective options, not only the
					// per-call overrides recorded when the span started.
					span.SetAttributes(requestAttributes(*route.Options)...)
				}
				if route.Dials != nil {
					span.SetAttributes(dialAttributes(*route.Dials)...)
				}
			}
			if conv != nil {
				span.SetAttributes(conversionAttributes(*conv)...)
			}
			span.End()
		}()

		for d := range in {
			switch v := d.(type) {
			case types.PartDelta:
				if !firstSeen && v.Text != "" {
					firstSeen = true
					ttft := time.Since(start)
					span.SetAttributes(attribute.Float64("gen_ai.response.time_to_first_chunk", ttft.Seconds()))
					if p.opts.metrics != nil {
						p.opts.metrics.RecordTimeToFirstChunk(ctx, "chat", p.vendor(), ttft)
					}
				}
			case types.UsageDelta:
				usage = usage.Merge(v)
				sawUsage = true
			case types.RouteDelta:
				// A router or split may emit one route per attempt; the last
				// one names the configuration that produced the response.
				route = v
				sawRoute = true
				attrs := routeAttributes(v)
				if v.Options != nil {
					attrs = append(attrs, requestAttributes(*v.Options)...)
				}
				if v.Dials != nil {
					attrs = append(attrs, dialAttributes(*v.Dials)...)
				}
				span.AddEvent("humagen.route.attempt", trace.WithAttributes(attrs...))
				// A conversion belongs to the attempt it was made for.
				conv = nil
			case types.ConversionDelta:
				// The last attempt's report is the serving one; every report
				// is an event, since a failed attempt's conversion was paid.
				r := v.Report
				conv = &r
				attrs := conversionAttributes(r)
				if v.Profile != "" {
					attrs = append(attrs, attribute.String("humagen.route.profile", v.Profile))
				}
				span.AddEvent("humagen.conversion", trace.WithAttributes(attrs...))
			case types.ErrorDelta:
				recordSpanError(span, v.Error, p.opts.redactor)
			}
			out <- d
		}
	}()
	return out
}

// usageAttributes renders merged usage as GenAI semantic convention attributes.
func usageAttributes(u types.UsageDelta) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.Int("gen_ai.usage.input_tokens", u.PromptTokens),
		attribute.Int("gen_ai.usage.output_tokens", u.CompletionTokens),
	}
	if u.CachedPromptTokens > 0 {
		attrs = append(attrs, attribute.Int("gen_ai.usage.cache_read.input_tokens", u.CachedPromptTokens))
	}
	if u.CacheWriteTokens > 0 {
		attrs = append(attrs, attribute.Int("gen_ai.usage.cache_creation.input_tokens", u.CacheWriteTokens))
	}
	if u.ResponseModel != "" {
		attrs = append(attrs, attribute.String("gen_ai.response.model", u.ResponseModel))
	}
	if u.ResponseID != "" {
		attrs = append(attrs, attribute.String("gen_ai.response.id", u.ResponseID))
	}
	if len(u.FinishReasons) > 0 {
		attrs = append(attrs, attribute.StringSlice("gen_ai.response.finish_reasons", u.FinishReasons))
	}
	if u.CacheHit {
		attrs = append(attrs, attribute.Bool("humagen.response.cache_hit", true))
	}
	return attrs
}

// localDials compiles the dials of a call to a provider that reports its
// capabilities, for the span attributes of a call that reports no route of
// its own. It returns the effective request and dial attributes, or nil
// when the call carries no dials. A router reports each attempt's dials on
// its route, which replaces these.
func (p *TracedProvider) localDials(opts *types.RequestOptions, tools []types.ToolDef) []attribute.KeyValue {
	if _, multi := wrapper.As[wrapper.MultiWrapper](p.Inner); multi {
		return nil
	}
	configured, _ := types.ProviderEffectiveOptions(p.Inner)
	all := configured
	if opts != nil {
		all = configured.Merge(*opts)
	}
	if !all.HasDials() {
		return nil
	}
	caps, ok := types.ProviderCapabilities(p.Inner)
	if !ok {
		return nil
	}
	ctx := types.DialContext{Tools: len(tools) > 0}
	if r, ok := wrapper.As[types.DialSurfaceReporter](p.Inner); ok {
		ctx.Surface = r.DialSurface()
	}
	eff, rep, err := types.CompileOptions(caps, all, ctx)
	if rep == nil {
		return nil
	}
	attrs := dialAttributes(*rep)
	if err == nil {
		attrs = append(attrs, requestAttributes(eff)...)
	}
	return attrs
}

// dialAttributes records how a call's dials compiled: every requested dial
// as "name:value", the mapped ones as "name:from→to", the dropped ones,
// and the policy in force.
func dialAttributes(r types.DialReport) []attribute.KeyValue {
	var requested []string
	for _, d := range r.Decisions {
		requested = append(requested, string(d.Dial)+":"+d.Requested)
	}
	attrs := []attribute.KeyValue{attribute.StringSlice("humagen.dials.requested", requested)}
	if mapped := r.Lines(types.DialMapped); len(mapped) > 0 {
		attrs = append(attrs, attribute.StringSlice("humagen.dials.mapped", mapped))
	}
	if dropped := r.Lines(types.DialDropped); len(dropped) > 0 {
		attrs = append(attrs, attribute.StringSlice("humagen.dials.dropped", dropped))
	}
	if r.Policy != "" {
		attrs = append(attrs, attribute.String("humagen.dials.policy", r.Policy))
	}
	return attrs
}

// routeAttributes records which routing profile, provider, model and
// experiment arm served a call. Empty fields are omitted.
func routeAttributes(r types.RouteDelta) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	add := func(key, value string) {
		if value != "" {
			attrs = append(attrs, attribute.String(key, value))
		}
	}
	add("humagen.route.profile", r.Profile)
	add("humagen.route.provider", r.Provider)
	add("humagen.route.model", r.Model)
	add("humagen.route.experiment", r.Experiment)
	add("humagen.route.variant", r.Variant)
	add("humagen.route.reason", r.Reason)
	add("humagen.route.preset", r.Preset)
	add("humagen.route.config_hash", r.ConfigHash)
	add("humagen.catalog.revision", r.CatalogRevision)
	return attrs
}

// conversionAttributes records how an attempt fitted its parts to the
// offering: the offering, the report hash, and one "path:action[:via]" entry
// per part that was not native.
func conversionAttributes(r types.ConversionReport) []attribute.KeyValue {
	var decisions []string
	for _, d := range r.Decisions {
		e := d.Path.String() + ":" + d.Action
		if d.Via != "" {
			e += ":" + d.Via
		}
		decisions = append(decisions, e)
	}
	return []attribute.KeyValue{
		attribute.String("humagen.conversion.offering", r.Offering),
		attribute.String("humagen.conversion.hash", r.Hash),
		attribute.StringSlice("humagen.conversion.decisions", decisions),
	}
}

// recordSpanError marks span as failed and attaches the error classification.
// The message is passed through redact, when set, before it reaches either the
// status description or the exception event.
func recordSpanError(span trace.Span, err error, redact func(string) string) {
	if err == nil {
		return
	}
	msg := err.Error()
	if redact != nil {
		msg = redact(msg)
		span.RecordError(redactedError{msg: msg})
	} else {
		span.RecordError(err)
	}
	span.SetStatus(codes.Error, msg)
	span.SetAttributes(errorAttributes(err)...)
}

// redactedError carries a scrubbed message to RecordError, so the exception
// event never sees the original text. The error's kind is still recorded
// separately through error.type.
type redactedError struct{ msg string }

func (e redactedError) Error() string { return e.msg }

// errorAttributes returns error.type plus the retry signals a classified error
// carries.
func errorAttributes(err error) []attribute.KeyValue {
	attrs := []attribute.KeyValue{attribute.String("error.type", errorType(err))}
	if !isClassified(err) {
		return attrs
	}
	attrs = append(attrs, attribute.Bool("humagen.error.transient", types.IsTransient(err)))
	if d := types.RetryAfter(err); d > 0 {
		attrs = append(attrs, attribute.Int64("humagen.error.retry_after_ms", d.Milliseconds()))
	}
	return attrs
}

// isClassified reports whether err carries an ErrorKind.
func isClassified(err error) bool {
	var pe *types.ProviderError
	var re *types.RemoteError
	var fe *types.FallbackError
	var te *types.ResponseTruncatedError
	return errors.As(err, &pe) || errors.As(err, &re) || errors.As(err, &fe) || errors.As(err, &te)
}

// errorType extracts a short error type string suitable for the error.type
// attribute. A classified error reports its kind ("rate_limit",
// "context_length", ...), so dashboards can group failures by cause rather
// than by Go type. A cancelled or timed-out context reports "canceled" or
// "timeout", a tool result flagged IsError reports "tool_error", and a
// recovered tool panic (an error with a ToolPanic() bool method that returns
// true) reports "panic". Anything else falls back to the Go type name.
func errorType(err error) string {
	var tre toolResultError
	var panicked interface{ ToolPanic() bool }
	switch {
	case errors.As(err, &panicked) && panicked.ToolPanic():
		return "panic"
	case errors.As(err, &tre):
		return "tool_error"
	case isClassified(err):
		return types.KindOf(err).String()
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return fmt.Sprintf("%T", err)
}
