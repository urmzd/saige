package extractor

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/dslipak/pdf"
)

const (
	pdfWorkerEnvironment = "HUMAGEN_INTERNAL_PDF_WORKER"
	pdfWorkerMemoryBytes = 512 << 20
	pdfWorkerHeapBytes   = 256 << 20
	pdfWorkerCPUSeconds  = 5
	pdfWorkerOutputBytes = PDFMaxTextBytes + 1<<20
	pdfWorkerErrorBytes  = 4 << 10
)

type pdfLimits struct {
	inputBytes    int
	pages         int
	pageTextBytes int
	textBytes     int
	elapsed       time.Duration
}

func defaultPDFLimits() pdfLimits {
	return pdfLimits{
		inputBytes:    PDFMaxInputBytes,
		pages:         PDFMaxPages,
		pageTextBytes: PDFMaxPageTextBytes,
		textBytes:     PDFMaxTextBytes,
		elapsed:       PDFMaxElapsed,
	}
}

type pdfTextPage struct {
	Number int
	Text   string
}

type pdfWorkerResponse struct {
	Pages   []pdfTextPage
	Error   string
	Limited bool
}

// init turns a copy of the current executable into the private PDF worker
// before the host application starts. The parent supplies only PDF bytes on
// stdin and retains no unsafe in-process fallback.
func init() {
	if os.Getenv(pdfWorkerEnvironment) != "1" {
		return
	}

	response := runPDFWorker()
	_ = gob.NewEncoder(os.Stdout).Encode(response)
	os.Exit(0)
}

func runPDFWorker() pdfWorkerResponse {
	runtime.GOMAXPROCS(1)
	debug.SetMemoryLimit(pdfWorkerHeapBytes)
	if err := constrainPDFWorker(); err != nil {
		return pdfWorkerResponse{Error: fmt.Sprintf("apply process limits: %v", err), Limited: true}
	}

	limits := defaultPDFLimits()
	data, err := io.ReadAll(io.LimitReader(os.Stdin, int64(limits.inputBytes)+1))
	if err != nil {
		return pdfWorkerResponse{Error: fmt.Sprintf("read input: %v", err)}
	}
	if len(data) > limits.inputBytes {
		return pdfWorkerResponse{
			Error:   fmt.Sprintf("input has more than %d bytes", limits.inputBytes),
			Limited: true,
		}
	}

	pages, err := extractPDFText(context.Background(), data, limits)
	if err != nil {
		return pdfWorkerResponse{Error: err.Error(), Limited: errors.Is(err, ErrPDFLimit)}
	}
	return pdfWorkerResponse{Pages: pages}
}

func extractPDFIsolated(ctx context.Context, data []byte) ([]pdfTextPage, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate pdf worker: %w", err)
	}

	workerCtx, cancel := context.WithTimeout(ctx, PDFMaxElapsed)
	defer cancel()
	cmd := exec.CommandContext(workerCtx, executable) //nolint:gosec // the worker is this executable in a restricted mode
	cmd.Env = pdfWorkerEnv()
	cmd.Stdin = bytes.NewReader(data)
	stdout := &cappedOutput{max: pdfWorkerOutputBytes}
	stderr := &cappedOutput{max: pdfWorkerErrorBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if errors.Is(workerCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: elapsed time exceeded %s", ErrPDFLimit, PDFMaxElapsed)
	}
	if stdout.overflow {
		return nil, fmt.Errorf("%w: worker output exceeds %d bytes", ErrPDFLimit, pdfWorkerOutputBytes)
	}
	if runErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return nil, fmt.Errorf("%w: worker stopped: %s", ErrPDFLimit, detail)
		}
		return nil, fmt.Errorf("%w: worker stopped: %v", ErrPDFLimit, runErr)
	}

	var response pdfWorkerResponse
	if err := gob.NewDecoder(bytes.NewReader(stdout.Bytes())).Decode(&response); err != nil {
		return nil, fmt.Errorf("decode pdf worker response: %w", err)
	}
	if response.Error != "" {
		if response.Limited {
			return nil, fmt.Errorf("%w: %s", ErrPDFLimit, response.Error)
		}
		return nil, errors.New(response.Error)
	}
	return response.Pages, nil
}

func pdfWorkerEnv() []string {
	env := []string{pdfWorkerEnvironment + "=1"}
	// Windows needs these variables for some system-library lookups. No
	// credentials or host application configuration enters the worker.
	for _, key := range []string{"SystemRoot", "WINDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func extractPDFText(ctx context.Context, data []byte, limits pdfLimits) ([]pdfTextPage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(data) > limits.inputBytes {
		return nil, fmt.Errorf("%w: input has %d bytes, limit %d", ErrPDFLimit, len(data), limits.inputBytes)
	}

	reader, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("parse pdf: %w", err)
	}
	numPages := reader.NumPage()
	if numPages < 0 || numPages > limits.pages {
		return nil, fmt.Errorf("%w: document has %d pages, limit %d", ErrPDFLimit, numPages, limits.pages)
	}

	deadline := time.Now().Add(limits.elapsed)
	pages := make([]pdfTextPage, 0, numPages)
	totalText := 0
	for pageNumber := 1; pageNumber <= numPages; pageNumber++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: elapsed time exceeded %s", ErrPDFLimit, limits.elapsed)
		}

		page := reader.Page(pageNumber)
		if page.V.IsNull() {
			continue
		}
		text, err := page.GetPlainText(nil)
		if err != nil {
			continue // preserve the existing behavior of skipping unreadable pages
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if len(text) > limits.pageTextBytes {
			return nil, fmt.Errorf("%w: page %d text has %d bytes, limit %d", ErrPDFLimit, pageNumber, len(text), limits.pageTextBytes)
		}
		if len(text) > limits.textBytes-totalText {
			return nil, fmt.Errorf("%w: extracted text exceeds %d bytes", ErrPDFLimit, limits.textBytes)
		}
		totalText += len(text)
		pages = append(pages, pdfTextPage{Number: pageNumber, Text: text})
	}
	return pages, nil
}

func validatePDFPages(pages []pdfTextPage, limits pdfLimits) error {
	if len(pages) > limits.pages {
		return fmt.Errorf("%w: worker returned %d sections, limit %d", ErrPDFLimit, len(pages), limits.pages)
	}
	totalText := 0
	previousPage := 0
	for _, page := range pages {
		if page.Number <= previousPage || page.Number > limits.pages {
			return fmt.Errorf("%w: worker returned invalid page number %d", ErrPDFLimit, page.Number)
		}
		if len(page.Text) > limits.pageTextBytes {
			return fmt.Errorf("%w: page %d text has %d bytes, limit %d", ErrPDFLimit, page.Number, len(page.Text), limits.pageTextBytes)
		}
		if len(page.Text) > limits.textBytes-totalText {
			return fmt.Errorf("%w: extracted text exceeds %d bytes", ErrPDFLimit, limits.textBytes)
		}
		totalText += len(page.Text)
		previousPage = page.Number
	}
	return nil
}

type cappedOutput struct {
	bytes.Buffer
	max      int
	overflow bool
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	written := len(p)
	remaining := w.max - w.Len()
	if remaining > 0 {
		keep := len(p)
		if keep > remaining {
			keep = remaining
		}
		_, _ = w.Buffer.Write(p[:keep])
	}
	if len(p) > remaining {
		w.overflow = true
	}
	return written, nil
}
