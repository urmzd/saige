package otel

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/urmzd/humagen-sdk/agent/types"
)

var _ types.Metrics = (*Metrics)(nil)

// Metrics implements types.Metrics using OpenTelemetry metrics,
// following the GenAI semantic conventions.
//
// Per the GenAI conventions, gen_ai.client.operation.duration is a single
// instrument disambiguated by the gen_ai.operation.name attribute (chat,
// execute_tool, invoke_agent). Registering it under one name avoids duplicate
// instrument warnings and double-counted histograms; the operation is keyed by
// attribute, not by a separate instrument.
type Metrics struct {
	tokenUsage        metric.Int64Histogram
	operationDuration metric.Float64Histogram
	timeToFirstChunk  metric.Float64Histogram
}

// NewMetrics creates an OTel-backed Metrics implementation.
func NewMetrics(meter metric.Meter) (*Metrics, error) {
	tokenUsage, err := meter.Int64Histogram("gen_ai.client.token.usage",
		metric.WithDescription("Measures number of input and output tokens used"),
		metric.WithUnit("{token}"),
	)
	if err != nil {
		return nil, err
	}

	operationDuration, err := meter.Float64Histogram("gen_ai.client.operation.duration",
		metric.WithDescription("GenAI operation duration"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, err
	}

	timeToFirstChunk, err := meter.Float64Histogram("gen_ai.client.operation.time_to_first_chunk",
		metric.WithDescription("Time from request start to the first streamed content chunk"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, err
	}

	return &Metrics{
		tokenUsage:        tokenUsage,
		operationDuration: operationDuration,
		timeToFirstChunk:  timeToFirstChunk,
	}, nil
}

// RecordTokenUsage implements types.Metrics.
func (m *Metrics) RecordTokenUsage(ctx context.Context, operationName, provider string, input, output int) {
	baseAttrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", operationName),
		attribute.String("gen_ai.provider.name", provider),
	}

	inputAttrs := append([]attribute.KeyValue{
		attribute.String("gen_ai.token.type", "input"),
	}, baseAttrs...)
	m.tokenUsage.Record(ctx, int64(input), metric.WithAttributes(inputAttrs...))

	outputAttrs := append([]attribute.KeyValue{
		attribute.String("gen_ai.token.type", "output"),
	}, baseAttrs...)
	m.tokenUsage.Record(ctx, int64(output), metric.WithAttributes(outputAttrs...))
}

// RecordCacheTokenUsage records prompt tokens served from and written to a
// provider-side prompt cache, as cache_read and cache_creation token types.
// Zero counts are skipped.
func (m *Metrics) RecordCacheTokenUsage(ctx context.Context, operationName, provider string, cacheRead, cacheWrite int) {
	for _, c := range []struct {
		kind  string
		count int
	}{{"cache_read", cacheRead}, {"cache_creation", cacheWrite}} {
		if c.count <= 0 {
			continue
		}
		m.tokenUsage.Record(ctx, int64(c.count), metric.WithAttributes(
			attribute.String("gen_ai.token.type", c.kind),
			attribute.String("gen_ai.operation.name", operationName),
			attribute.String("gen_ai.provider.name", provider),
		))
	}
}

// RecordTimeToFirstChunk records how long a streaming call took to produce its
// first content chunk.
func (m *Metrics) RecordTimeToFirstChunk(ctx context.Context, operationName, provider string, d time.Duration) {
	m.timeToFirstChunk.Record(ctx, d.Seconds(), metric.WithAttributes(
		attribute.String("gen_ai.operation.name", operationName),
		attribute.String("gen_ai.provider.name", provider),
	))
}

// RecordToolCall implements types.Metrics.
func (m *Metrics) RecordToolCall(ctx context.Context, toolName string, duration time.Duration, err error) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", "execute_tool"),
		attribute.String("gen_ai.tool.name", toolName),
	}
	if err != nil {
		attrs = append(attrs, attribute.String("error.type", errorType(err)))
	}
	m.operationDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordProviderCall implements types.Metrics.
func (m *Metrics) RecordProviderCall(ctx context.Context, operationName, provider string, duration time.Duration, err error) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", operationName),
		attribute.String("gen_ai.provider.name", provider),
	}
	if err != nil {
		attrs = append(attrs, attribute.String("error.type", errorType(err)))
	}
	m.operationDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordAgentInvocation implements types.Metrics.
func (m *Metrics) RecordAgentInvocation(ctx context.Context, agentID string, duration time.Duration) {
	m.RecordAgentOutcome(ctx, agentID, duration, nil)
}

// RecordAgentOutcome records an agent run like RecordAgentInvocation, and adds
// error.type when the run failed, so a failure rate can be computed from the
// duration histogram.
func (m *Metrics) RecordAgentOutcome(ctx context.Context, agentID string, duration time.Duration, err error) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", "invoke_agent"),
		attribute.String("gen_ai.agent.name", agentID),
	}
	if err != nil {
		attrs = append(attrs, attribute.String("error.type", errorType(err)))
	}
	m.operationDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}
