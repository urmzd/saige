package extractor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/urmzd/humagen-sdk/rag/internal/textclean"
	"github.com/urmzd/humagen-sdk/rag/types"
)

const (
	// PDFMaxInputBytes is the largest encoded PDF the built-in extractor reads.
	PDFMaxInputBytes = 32 << 20
	// PDFMaxPages bounds parser and downstream section work.
	PDFMaxPages = 1000
	// PDFMaxPageTextBytes bounds one page's expanded text.
	PDFMaxPageTextBytes = 1 << 20
	// PDFMaxTextBytes bounds all expanded text retained from one PDF.
	PDFMaxTextBytes = 8 << 20
	// PDFMaxElapsed bounds wall-clock work in the isolated parser process.
	PDFMaxElapsed = 10 * time.Second
)

// ErrPDFLimit reports that PDF extraction exceeded an encoded-input,
// page-count, expanded-text, process-memory, CPU, or elapsed-work budget.
var ErrPDFLimit = errors.New("pdf extraction limit exceeded")

// PDF extracts text content from PDF documents, creating one section per page.
type PDF struct{}

// Extract parses a PDF in a resource-limited child process and creates
// sections from each page's text content.
func (e *PDF) Extract(ctx context.Context, raw *types.RawDocument) (*types.Document, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw.Data) > PDFMaxInputBytes {
		return nil, fmt.Errorf("%w: input has %d bytes, limit %d", ErrPDFLimit, len(raw.Data), PDFMaxInputBytes)
	}

	pages, err := extractPDFIsolated(ctx, raw.Data)
	if err != nil {
		return nil, err
	}
	if err := validatePDFPages(pages, defaultPDFLimits()); err != nil {
		return nil, err
	}

	docUUID := uuid.New().String()
	now := time.Now()

	sections := make([]types.Section, 0, len(pages))
	for _, page := range pages {
		secUUID := uuid.New().String()
		varUUID := uuid.New().String()
		sections = append(sections, types.Section{
			UUID:         secUUID,
			DocumentUUID: docUUID,
			Index:        page.Number - 1,
			Heading:      fmt.Sprintf("Page %d", page.Number),
			Variants: []types.ContentVariant{{
				UUID:        varUUID,
				SectionUUID: secUUID,
				ContentType: types.ContentText,
				MIMEType:    "application/pdf",
				Text:        strings.TrimSpace(page.Text),
				Metadata:    raw.Metadata,
			}},
		})
	}

	title := raw.SourceURI
	if len(sections) > 0 {
		title = titleFromText(sections[0].Variants[0].Text)
	}

	out := &types.Document{
		UUID:      docUUID,
		SourceURI: raw.SourceURI,
		Title:     title,
		Metadata:  raw.Metadata,
		Sections:  sections,
		CreatedAt: now,
		UpdatedAt: now,
	}
	textclean.Document(out)
	return out, nil
}
