package provider

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/provider/wrapper"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// wire records every request body an adapter sends, and answers with reply.
type wire struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (w *wire) server(t *testing.T, contentType, reply string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.mu.Lock()
		w.bodies = append(w.bodies, raw)
		w.mu.Unlock()
		rw.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(rw, reply)
	}))
	t.Cleanup(s.Close)
	return s
}

func (w *wire) all() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return bytes.Join(w.bodies, []byte("\n"))
}

// redirect sends every request to target, whatever host it names.
type redirect struct{ target *url.URL }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

// leakyHistory is a conversation with the run's own records in it. Every
// provider request is built from types.ModelMessages, which only
// types.ForModel makes, so no adapter can be handed one of these records:
// this test sends one through every adapter, streaming and batch, and reads
// what reached the wire.
func leakyHistory() types.ModelMessages {
	return types.ForModel([]types.Message{
		types.UserMsg(types.Text("hello")),
		types.InternalMsg(types.StatusPart{Phase: types.RunStarted, Reason: "SECRET-status"}),
		types.SystemMessage{Parts: []types.SystemPart{types.Text("SECRET-tool-exec output")}, Visibility: types.VisibilityInternal},
		types.AssistantMessage{Parts: []types.AssistantPart{types.Text("SECRET-note")}, Visibility: types.VisibilityInternal},
		types.UserMsg(types.Text("again")),
	})
}

func TestNoAdapterReceivesAnInternalMessage(t *testing.T) {
	const anthropicReply = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-5\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	const openaiReply = "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":0,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	const ollamaReply = `{"model":"qwen3:4b","done":true}` + "\n"
	const googleReply = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n"
	for _, tt := range []struct {
		name, model, contentType, reply string
		google                          bool
	}{
		{"anthropic", "claude-sonnet-4-5", "text/event-stream", anthropicReply, false},
		{"openai", "gpt-4o", "text/event-stream", openaiReply, false},
		{"ollama", "qwen3:4b", "application/x-ndjson", ollamaReply, false},
		{"google", "gemini-2.5-flash", "text/event-stream", googleReply, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var w wire
			server := w.server(t, tt.contentType, tt.reply)
			cfg := Config{Model: types.ModelID(tt.model), APIKey: "k", BaseURL: server.URL, Getenv: env(nil)}
			switch {
			case tt.name == "ollama":
				cfg.APIKey = ""
			case tt.google:
				target, _ := url.Parse(server.URL)
				cfg.BaseURL, cfg.HTTPClient = "", &http.Client{Transport: redirect{target}}
			}
			p, err := Build(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			ch, err := p.Stream(context.Background(), types.Request{Messages: leakyHistory()})
			if err != nil {
				t.Fatal(err)
			}
			for range ch {
			}
			streamed := len(w.all())
			batch, isBatch := wrapper.As[types.BatchProvider](p)
			t.Logf("%s: batch adapter %v", tt.name, isBatch)
			if isBatch {
				// What the vendor answers does not matter: what was sent does.
				_, _ = batch.Submit(context.Background(), []types.BatchRequest{{CustomID: "a", Messages: leakyHistory()}},
					types.BatchSubmitOptions{})
				if !strings.Contains(string(w.all()[streamed:]), "again") {
					t.Errorf("the %s batch never reached the wire", tt.name)
				}
			}
			sent := w.all()
			if !strings.Contains(string(sent), "again") {
				t.Fatalf("the conversation never reached the wire: %s", sent)
			}
			if strings.Contains(string(sent), "SECRET") {
				t.Fatalf("an internal message reached the %s wire:\n%s", tt.name, sent)
			}
		})
	}
}
