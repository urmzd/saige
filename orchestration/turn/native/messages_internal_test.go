package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"

	sdktypes "github.com/urmzd/humagen-sdk/agent/types"
)

func TestPublishedToolArgumentsAreSanitizedAndScoped(t *testing.T) {
	tr := newTranslator(scrubToken)
	path := []string{"parent", "child|#"}
	sibling := []string{"parent/child|#"}
	untrusted := &sdktypes.ToolExecArguments{
		JSON: json.RawMessage(`{"token":"untrusted-metadata"}`), FromExecution: true,
	}
	request := func(scope []string, user, token string) {
		tr.Delta(journal.Nest(scope, sdktypes.PartEnd{Part: sdktypes.ToolCallPart{
			ID: "c1", Name: "login", Arguments: map[string]any{"user": user, "token": token},
		}}))
	}
	request(nil, "root", "root-token")
	request(path, "asked", "requested-token")
	request(sibling, "sibling", "sibling-token")

	publish := func(scope []string, d sdktypes.Delta) (event.Body, sdktypes.Delta) {
		t.Helper()
		nested := journal.Nest(scope, d)
		legacy, ok := tr.Delta(nested)
		if !ok {
			t.Fatal("missing legacy body")
		}
		out, ok := tr.sanitize(nested, legacy)
		if !ok {
			t.Fatal("missing typed delta")
		}
		b, err := journal.EncodeDelta(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"root-token", "requested-token", "approved-token", "sibling-token", "untrusted-metadata"} {
			if bytes.Contains(b.Data, []byte(secret)) {
				t.Errorf("published secret %q", secret)
			}
		}
		decoded, parent, err := journal.DecodeDelta(b)
		if err != nil || !reflect.DeepEqual(parent, scope) {
			t.Fatalf("scope = %v, error = %v, want %v", parent, err, scope)
		}
		return legacy, decoded
	}

	legacy, d := publish(path, sdktypes.ToolExecStartDelta{ToolCallID: "c1", Name: "login", Arguments: untrusted})
	start := d.(sdktypes.ToolExecStartDelta).Arguments
	if start == nil || start.FromExecution || !bytes.Equal(start.JSON, legacy.(event.ToolCall).Arguments) ||
		string(start.JSON) != `{"token":"[redacted]","user":"asked"}` {
		t.Fatalf("nested requested arguments = %+v, want the sanitized legacy arguments", start)
	}

	oversized := strings.Repeat("x", event.MaxToolArguments)
	tr.Ran("c1", "login", map[string]any{"user": oversized, "token": "approved-token"}, path...)
	legacy, d = publish(path, sdktypes.ToolExecEndDelta{ToolCallID: "c1", Name: "login", Arguments: untrusted})
	end := d.(sdktypes.ToolExecEndDelta).Arguments
	size := len(`{"token":"[redacted]","user":""}`) + len(oversized)
	if end == nil || !end.FromExecution || len(end.JSON) != 0 || end.Bytes != size ||
		end.Bytes != legacy.(event.ToolDone).ArgumentsBytes {
		t.Fatalf("nested done arguments = %+v, want the legacy oversized count %d from execution", end, size)
	}
	_, d = publish(sibling, sdktypes.ToolExecEndDelta{ToolCallID: "c1", Name: "login", Error: "denied"})
	end = d.(sdktypes.ToolExecEndDelta).Arguments
	if end == nil || end.FromExecution || string(end.JSON) != `{"token":"[redacted]","user":"sibling"}` {
		t.Fatalf("sibling done arguments = %+v, want only the sibling's request", end)
	}
	legacy, d = publish(nil, sdktypes.ToolExecEndDelta{ToolCallID: "c1", Name: "login", Error: "denied", Arguments: untrusted})
	end = d.(sdktypes.ToolExecEndDelta).Arguments
	if end == nil || end.FromExecution || !bytes.Equal(end.JSON, legacy.(event.ToolDone).Arguments) ||
		string(end.JSON) != `{"token":"[redacted]","user":"root"}` {
		t.Fatalf("denied root arguments = %+v, want sanitized requested arguments without execution provenance", end)
	}
}

// scrubToken is a deployment's ToolArguments: it hides a token argument.
func scrubToken(_ string, args json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return nil
	}
	if _, ok := m["token"]; ok {
		m["token"] = "[redacted]"
	}
	out, _ := json.Marshal(m)
	return out
}

func TestTypedRetrievalCitationCarriesTheHostsSourceCoordinates(t *testing.T) {
	var records []event.Body
	m := newMessages(newTranslator(nil), func(b event.Body) error {
		records = append(records, b)
		return nil
	}, nil)
	citation := event.Citation{
		Label: "[policy]", Text: "A specific passage", Index: 3,
		Source: event.Provenance{
			DocumentUUID: "doc", DocumentTitle: "Policy", SourceURI: "https://example.test/policy",
			SectionUUID: "section", SectionHeading: "Release", SectionIndex: 12,
		},
	}
	if err := m.citations([]event.Body{citation}); err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("record count = %d", len(records))
	}
	record, ok := records[0].(event.MessageDelta)
	if !ok {
		t.Fatalf("citation published as %T", records[0])
	}
	delta, path, err := journal.DecodeDelta(record)
	if err != nil || len(path) != 0 {
		t.Fatalf("decode = %#v, %v, %v", delta, path, err)
	}
	got, ok := delta.(sdktypes.CitationDelta)
	want := sdktypes.RetrievalSource{Label: "[policy]", DocumentID: "doc", SectionID: "section", SectionHeading: "Release", SectionIndex: 12}
	if !ok || got.Retrieval == nil || *got.Retrieval != want || got.Citation.Ordinal != 4 ||
		got.Citation.Kind != sdktypes.CitationRetrieval || got.Citation.Quote != citation.Text ||
		got.Citation.Title != citation.Source.DocumentTitle || got.Citation.URI != citation.Source.SourceURI {
		t.Fatalf("typed citation = %#v, source = %#v", got, got.Retrieval)
	}
	filtered, allowed := m.t.sanitize(got, nil)
	if normal, ok := filtered.(sdktypes.CitationDelta); !allowed || !ok || normal.Retrieval != nil {
		t.Fatalf("ordinary tool citation could supply host coordinates: %#v", filtered)
	}
}

// A delta is published as people may see it: arguments redacted as the
// legacy events redact them, never in fragments, no signature, no media
// bytes, and nothing of the run's lifecycle or accounting, which the host
// publishes as records. Nested deltas are scrubbed the same way.
func TestPublishedDeltasAreScrubbed(t *testing.T) {
	login := sdktypes.ToolCallPart{ID: "c1", Name: "login", Arguments: map[string]any{"token": "s3cret", "user": "ana"}}
	scrubbed := sdktypes.ToolCallPart{ID: "c1", Name: "login", Arguments: map[string]any{"token": "[redacted]", "user": "ana"}}
	for _, tc := range []struct {
		name string
		in   sdktypes.Delta
		want sdktypes.Delta // nil: not published
	}{
		{"argument fragment", sdktypes.PartDelta{Index: 1, Args: `{"token":"s3`}, nil},
		{"text", sdktypes.PartDelta{Index: 0, Text: "hi"}, sdktypes.PartDelta{Index: 0, Text: "hi"}},
		{"signature", sdktypes.PartDelta{Index: 0, Signature: "sig"}, nil},
		{"audio bytes", sdktypes.PartDelta{Index: 0, Data: []byte{1, 2}}, nil},
		{"complete call", sdktypes.PartEnd{Index: 1, Part: login}, sdktypes.PartEnd{Index: 1, Part: scrubbed}},
		{"reasoning", sdktypes.PartEnd{Index: 0, Part: sdktypes.ThinkingPart{Text: "t", Signature: "sig"}},
			sdktypes.PartEnd{Index: 0, Part: sdktypes.ThinkingPart{Text: "t"}}},
		{"nested call", sdktypes.ToolExecDelta{ToolCallID: "a1", Inner: sdktypes.PartEnd{Index: 1, Part: login}},
			sdktypes.ToolExecDelta{ToolCallID: "a1", Inner: sdktypes.PartEnd{Index: 1, Part: scrubbed}}},
		{"nested tool output", sdktypes.ToolExecDelta{ToolCallID: "a1", Inner: sdktypes.PartDelta{Text: "compiling"}},
			sdktypes.ToolExecDelta{ToolCallID: "a1", Inner: sdktypes.PartDelta{Text: "compiling"}}},
		{"marker", sdktypes.MarkerDelta{ToolCallID: "c1", ToolName: "login", Arguments: map[string]any{"token": "s3cret"},
			Interrupt: &sdktypes.Interrupt{ID: "i1", Payload: json.RawMessage(`{"token":"s3cret"}`)}},
			sdktypes.MarkerDelta{ToolCallID: "c1", ToolName: "login", Interrupt: &sdktypes.Interrupt{ID: "i1"}}},
		{"tool end", sdktypes.ToolExecEndDelta{ToolCallID: "c1", Result: "ok",
			Parts: []sdktypes.ToolOutputPart{sdktypes.Image(sdktypes.Bytes(sdktypes.MediaPNG, []byte{1}))}},
			sdktypes.ToolExecEndDelta{ToolCallID: "c1", Result: "ok"}},
		{"usage", sdktypes.UsageDelta{PromptTokens: 3}, nil},
		{"error", sdktypes.ErrorDelta{Error: errors.New("boom")}, nil},
		{"route", sdktypes.RouteDelta{Model: "m"}, nil},
		{"done", sdktypes.DoneDelta{}, nil},
		{"stopped", sdktypes.StoppedDelta{Reason: "r"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTranslator(scrubToken)
			b, _ := tr.Delta(tc.in)
			got, ok := tr.sanitize(tc.in, b)
			if tc.want == nil {
				if ok {
					t.Fatalf("published %#v", got)
				}
				return
			}
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("sanitize = %#v, %v; want %#v", got, ok, tc.want)
			}
		})
	}
	if login.Arguments["token"] != "s3cret" {
		t.Fatal("sanitizing changed the call the tool runs with")
	}
}

// Tool output is published bounded: a 4 MiB result or streamed fragment is
// cut at a character boundary with a marker, and media a server tool
// produced is published as metadata, never as bytes. Each still encodes.
func TestPublishedToolOutputIsBounded(t *testing.T) {
	tr := newTranslator(nil)
	huge := strings.Repeat("é", 2<<20) // 4 MiB of two-byte characters
	png := sdktypes.Image(sdktypes.Bytes(sdktypes.MediaPNG, []byte(strings.Repeat("x", 1<<20))))
	for name, d := range map[string]sdktypes.Delta{
		"tool end":       sdktypes.ToolExecEndDelta{ToolCallID: "c1", Result: huge, Error: huge},
		"streamed":       sdktypes.ToolExecDelta{ToolCallID: "c1", Inner: sdktypes.PartDelta{Text: huge}},
		"nested answer":  sdktypes.ToolExecDelta{ToolCallID: "c1", Inner: sdktypes.PartEnd{Part: sdktypes.Text(huge)}},
		"citation quote": sdktypes.CitationDelta{Citation: sdktypes.Citation{Quote: huge}},
		"server tool media": sdktypes.PartEnd{Index: 0, Part: sdktypes.ServerToolResultPart{CallID: "s1",
			ToolKind: sdktypes.ServerToolCodeExecution, Text: huge, Result: json.RawMessage(`"` + strings.Repeat("y", 1<<20) + `"`),
			Outputs: []sdktypes.Part{png}}},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := tr.Delta(d)
			out, ok := tr.sanitize(d, b)
			if !ok {
				t.Fatal("not published")
			}
			encoded, err := journal.EncodeDelta(out)
			if err != nil {
				t.Fatalf("EncodeDelta: %v", err)
			}
			raw, _ := json.Marshal(encoded)
			// Two clipped fields at most, each with its JSON escaping.
			if len(raw) > 3*event.MaxToolOutput {
				t.Fatalf("published %d bytes", len(raw))
			}
			if strings.Contains(string(raw), "eHh4eHh4") { // base64 of the image's bytes
				t.Fatalf("published media bytes: %.200s", raw)
			}
		})
	}
	clipped := journal.Clip(huge)
	if len(clipped) > event.MaxToolOutput || !utf8.ValidString(clipped) || !strings.Contains(clipped, "more bytes left out") {
		t.Fatalf("Clip gave %d bytes, valid %v", len(clipped), utf8.ValidString(clipped))
	}
	if journal.Clip("short") != "short" {
		t.Fatal("Clip changed short text")
	}
}
