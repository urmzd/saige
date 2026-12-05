package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/urmzd/saige/agent/agenttest"
	dqueue "github.com/urmzd/saige/durable/queue"
	drun "github.com/urmzd/saige/durable/run"

	"github.com/urmzd/saige/orchestration/runtime"
	"github.com/urmzd/saige/orchestration/turn/native"
)

// legacyGolden is a run recorded by the release before the message model, on
// its bus and in its durable journal. SAIGE_UPDATE_GOLDEN=1 rewrites it; it
// was written from origin/main, and a deployment that sets no event mode
// must keep producing it byte for byte.
var legacyGolden = filepath.Join("testdata", "legacy_run.golden.jsonl")

// A deployment that does not choose an event mode publishes and stores
// exactly what it did before the message model existed: the same types, the
// same fields, the same bytes.
func TestTheLegacyModeIsByteIdenticalToTheReleaseBefore(t *testing.T) {
	w := newWorld(t)
	p := newParkingWith(t, w, func(s *newSpec) { s.Approvals = nil },
		sayThenCall("Deploying.", "c1", "deploy", map[string]any{"env": "prod"}),
		agenttest.TextResponse("Deployed to prod."))
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	rt := p.rt(t, runtime.WithClock(func() time.Time { return at }))
	p.workers(t, rt, 1, 0)
	runID := p.accept(t, rt, tag("ops", "evt-1", "ship the fix"))
	p.result(t, rt, runID)

	var bus bytes.Buffer
	for _, e := range p.bus.of(runID) {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		bus.Write(raw)
		bus.WriteByte('\n')
	}
	if os.Getenv("SAIGE_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacyGolden, bus.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(legacyGolden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bus.Bytes(), want) {
		t.Fatalf("the bus differs from the release before\n got:\n%s\nwant:\n%s", bus.Bytes(), want)
	}

	// The durable journal holds the same events, byte for byte, apart from
	// the lifecycle and records the bus deduplicates and the journal keeps.
	log, ok := w.queue.(dqueue.DeltaLog)
	if !ok {
		t.Skip("the queue keeps no journal")
	}
	deltas, _, err := log.Read(context.Background(), runID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	published := map[string]bool{}
	for _, line := range bytes.Split(bytes.TrimSpace(want), []byte("\n")) {
		published[string(line)] = true
	}
	for _, d := range deltas {
		if d.Kind == drun.DeltaAttempt || d.Kind == drun.DeltaSeal || len(d.Payload) == 0 {
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, d.Payload); err != nil {
			t.Fatal(err)
		}
		if !published[compact.String()] {
			t.Errorf("the journal holds an entry the release before never wrote: %s", d.Payload)
		}
	}
}

type newSpec = native.Spec
