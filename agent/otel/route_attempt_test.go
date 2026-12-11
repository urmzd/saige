package otel

import (
	"context"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/provider/retry"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

func TestRouteAttemptsAreSpanEvents(t *testing.T) {
	t1, t2 := 0.9, 0.2
	inner := &fakeProvider{deltas: []types.Delta{
		types.RouteDelta{Profile: "p/a", Provider: "openai", Preset: "p", ConfigHash: "ha", CatalogRevision: "rev",
			Options: &types.RequestOptions{Temperature: &t1}},
		types.RouteDelta{Profile: "p/b", Provider: "google", Preset: "p", ConfigHash: "hb", CatalogRevision: "rev", Reason: "failover",
			Options: &types.RequestOptions{Temperature: &t2}},
		types.PartDelta{Index: 0, Text: "ok"},
	}}
	tracer, rec := newSpyTracer()
	ch, err := must.Get(NewTracedProvider(inner, tracer)).Stream(context.Background(), types.Request{})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	s := rec.named("chat m1")[0]
	if len(s.events) != 2 || s.events[0].name != "humagen.route.attempt" {
		t.Fatalf("events %+v", s.events)
	}
	if v := s.events[0].attrs["gen_ai.request.temperature"]; v.AsFloat64() != 0.9 {
		t.Fatalf("first attempt temperature %v", v)
	}
	if v, _ := s.attr("gen_ai.request.temperature"); v.AsFloat64() != 0.2 {
		t.Fatalf("span must carry the serving attempt's options, got %v", v)
	}
	for key, want := range map[string]string{"humagen.route.preset": "p", "humagen.route.config_hash": "hb", "humagen.catalog.revision": "rev"} {
		if got := s.str(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestProviderNameSkipsDecorators(t *testing.T) {
	inner := must.Get(retry.New(&fakeProvider{deltas: []types.Delta{types.PartDelta{Index: 0, Text: "ok"}}}, retry.DefaultConfig()))
	tracer, rec := newSpyTracer()
	ch, err := must.Get(NewTracedProvider(inner, tracer)).Stream(context.Background(), types.Request{})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if got := rec.named("chat m1")[0].str("gen_ai.provider.name"); got != "fake" {
		t.Fatalf("gen_ai.provider.name = %q, want the adapter beneath the retry decorator", got)
	}
}

func TestConversionReportsAreSpanEventsAndAttributes(t *testing.T) {
	rep := types.ConversionReport{Offering: "anthropic/claude-haiku-5-5@anthropic", Hash: "h1", Decisions: []types.ConversionDecision{
		{Path: types.PartPath{Message: 1, Part: 1, Nested: -1}, Kind: types.KindAudio, Action: types.DecisionTranscribed, Via: "transcribe@1"}}}
	inner := &fakeProvider{deltas: []types.Delta{
		types.RouteDelta{Profile: "p/a"},
		types.ConversionDelta{Profile: "p/a", Report: rep},
		types.PartDelta{Index: 0, Text: "ok"},
	}}
	tracer, rec := newSpyTracer()
	ch, err := must.Get(NewTracedProvider(inner, tracer)).Stream(context.Background(), types.Request{})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	s := rec.named("chat m1")[0]
	if len(s.events) != 2 || s.events[1].name != "humagen.conversion" {
		t.Fatalf("events %+v", s.events)
	}
	if s.str("humagen.conversion.hash") != "h1" || s.str("humagen.conversion.offering") != rep.Offering {
		t.Fatalf("conversion attributes missing")
	}
	if v, _ := s.attr("humagen.conversion.decisions"); len(v.AsStringSlice()) != 1 || v.AsStringSlice()[0] != "1.1:transcribed:transcribe@1" {
		t.Fatalf("decisions = %v", v.AsStringSlice())
	}
}
