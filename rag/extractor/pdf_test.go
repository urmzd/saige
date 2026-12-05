package extractor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestExtractPDFTextRejectsPageBudget(t *testing.T) {
	limits := defaultPDFLimits()
	limits.pages = 1
	if _, err := extractPDFText(context.Background(), testPDFPages(2), limits); !errors.Is(err, ErrPDFLimit) {
		t.Fatalf("err = %v, want ErrPDFLimit", err)
	}
}

func TestValidatePDFPagesRejectsExpandedTextBudgets(t *testing.T) {
	tests := []struct {
		name  string
		pages []pdfTextPage
	}{
		{name: "per page", pages: []pdfTextPage{{Number: 1, Text: "12345"}}},
		{name: "aggregate", pages: []pdfTextPage{{Number: 1, Text: "1234"}, {Number: 2, Text: "5678"}}},
		{name: "sections", pages: []pdfTextPage{{Number: 1, Text: "1"}, {Number: 2, Text: "2"}, {Number: 3, Text: "3"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limits := defaultPDFLimits()
			limits.pages = 2
			limits.pageTextBytes = 4
			limits.textBytes = 6
			if err := validatePDFPages(tt.pages, limits); !errors.Is(err, ErrPDFLimit) {
				t.Fatalf("err = %v, want ErrPDFLimit", err)
			}
		})
	}
}

func TestValidatePDFPagesKeepsOrdinaryText(t *testing.T) {
	limits := defaultPDFLimits()
	pages := []pdfTextPage{{Number: 1, Text: "first"}, {Number: 2, Text: "second"}}
	if err := validatePDFPages(pages, limits); err != nil {
		t.Fatal(err)
	}
}

func TestExtractPDFTextHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := extractPDFText(ctx, nil, defaultPDFLimits()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// testPDFPages builds a valid page tree without content streams. The page
// budget is checked from the tree before any page text is extracted.
func testPDFPages(count int) []byte {
	kids := make([]string, count)
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"",
	}
	for i := range count {
		objectNumber := i + 3
		kids[i] = fmt.Sprintf("%d 0 R", objectNumber)
		objects = append(objects, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 144] >>")
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", joinPDFTokens(kids), count)

	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, object := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.Bytes()
}

func joinPDFTokens(tokens []string) string {
	var b bytes.Buffer
	for i, token := range tokens {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(token)
	}
	return b.String()
}
