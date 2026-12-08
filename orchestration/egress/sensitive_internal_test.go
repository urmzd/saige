package egress

import (
	"context"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/address"
	"github.com/urmzd/humagen-sdk/orchestration/connector"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

func TestSelectedRequiresSensitiveOptIn(t *testing.T) {
	binding := Binding{Subscription: connector.Subscription{
		Channels: []string{"github://"},
		Types:    []string{"run"},
	}}
	matched := 0
	for _, typ := range event.Types() {
		entry, ok := event.Lookup(typ)
		if !ok || !entry.Sensitive || !event.Selects("run", typ) {
			continue
		}
		matched++
		if selected(binding, event.Envelope{Channel: "github://acme/repo/issues/1", Type: typ}) {
			t.Errorf("broad run subscription selected sensitive type %s", typ)
		}
	}
	if matched == 0 {
		t.Fatal("catalog has no sensitive run types to exercise")
	}

	if !selected(binding, event.Envelope{Channel: "github://acme/repo/issues/1", Type: event.TypeCompleted}) {
		t.Error("broad run subscription did not select a non-sensitive run event")
	}

	binding.Sensitive = true
	if !selected(binding, event.Envelope{Channel: "github://acme/repo/issues/1", Type: event.TypeCitation}) {
		t.Error("explicitly authorized subscription did not select a sensitive run event")
	}
	if selected(binding, event.Envelope{Channel: "github://acme/repo/issues/1", Type: event.TypeMessage}) {
		t.Error("sensitive authorization bypassed the message family's separate opt-in")
	}
}

type nativeSink struct{}

func (nativeSink) Name() string { return "github" }
func (nativeSink) Deliver(context.Context, address.Address, event.Envelope) error {
	return nil
}

type nativeResolver struct{ sink connector.Sink }

func (r nativeResolver) Sinks() []connector.Sink { return []connector.Sink{r.sink} }

func TestNativeBindingAllowsSensitiveRunEvents(t *testing.T) {
	bindings := Bindings(nativeResolver{sink: nativeSink{}})
	if len(bindings) != 1 {
		t.Fatalf("Bindings returned %d entries, want 1", len(bindings))
	}
	binding := bindings[0]
	if !binding.Sensitive {
		t.Fatal("native binding did not opt into sensitive events")
	}
	if !selected(binding, event.Envelope{Channel: "github://acme/repo/issues/1", Type: event.TypeCitation}) {
		t.Error("native binding did not select a sensitive event on its own surface")
	}
	if selected(binding, event.Envelope{Channel: "slack://T1/C1", Type: event.TypeCitation}) {
		t.Error("native binding selected a sensitive event from another surface")
	}
}
