package openai

import (
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/provider/catalog"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

// TestImageModelsTakePDF checks the catalog against OpenAI's PDF guide
// (https://developers.openai.com/api/docs/guides/pdf-files): PDF input
// "requires a model that accepts image inputs", so every model listed with
// image input (https://developers.openai.com/api/docs/models/gpt-6.2-sol)
// reports native PDF input.
func TestImageModelsTakePDF(t *testing.T) {
	for _, m := range []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6-luna", "gpt-5.5", "gpt-5.4", "gpt-5.2-pro"} {
		caps, ok := catalog.Lookup(types.ProviderName("openai"), m)
		if !ok {
			t.Fatalf("%s: not in the catalog", m)
		}
		if !caps.Media.Supports(types.MediaPDF) {
			t.Errorf("%s: no native PDF input", m)
		}
	}
}

// TestPDFWireFormat checks the PDF part for gpt-6.2-sol on both surfaces:
// a Chat Completions "file" part and a Responses "input_file" item, each
// with file_data as a base64 data URL and a filename.
func TestPDFWireFormat(t *testing.T) {
	const model = "gpt-6.2-sol"
	req := types.Request{Messages: types.ForModel([]types.Message{types.UserMsg(
		types.Text("summarize"),
		types.Document(types.Source{MediaType: types.MediaPDF, Filename: "paper.pdf"}.With(types.Bytes(types.MediaPDF, pdfData))),
	)})}
	const data = `"file_data":"data:application/pdf;base64,JVBERi0xLjQgZml4dHVyZQ=="`

	_, chat, err := must.Get(New(Config{APIKey: "k", Model: types.ModelID(model)})).chatParams(req)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(string(indentJSON(t, chat)), " ", "")
	got = strings.ReplaceAll(got, "\n", "")
	if !strings.Contains(got, `"file":{`+data+`,"filename":"paper.pdf"},"type":"file"`) {
		t.Errorf("chat body lacks the documented file part:\n%s", got)
	}

	_, resp, err := must.Get(NewResponses(Config{APIKey: "k", Model: types.ModelID(model)})).requestParams(req)
	if err != nil {
		t.Fatal(err)
	}
	got = strings.ReplaceAll(string(indentJSON(t, resp)), " ", "")
	got = strings.ReplaceAll(got, "\n", "")
	if !strings.Contains(got, data+`,"filename":"paper.pdf","type":"input_file"`) {
		t.Errorf("responses body lacks the documented input_file item:\n%s", got)
	}
}
