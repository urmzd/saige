// Package searxng provides an HTTP client for SearXNG metasearch instances.
package searxng

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

const (
	maxResponseBytes        int64 = 1 << 20
	maxDecodedResults             = 100
	maxReturnedResults            = 8
	maxTitleBytes                 = 8 << 10
	maxURLBytes                   = 8 << 10
	maxContentBytes               = 64 << 10
	maxAggregateResultBytes       = 512 << 10
	maxJSONDepth                  = 32
)

// Result is a single search result from SearXNG.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

type searxngResult struct {
	Title   string
	URL     string
	Content string
}

// Client talks to a SearXNG instance over HTTP.
type Client struct {
	http    *http.Client
	baseURL string
}

// New creates a SearXNG client for the given base URL.
func New(baseURL string) *Client {
	return &Client{
		baseURL: baseURL,
		http: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

// Search queries SearXNG and returns deduplicated results (up to 8).
func (c *Client) Search(ctx context.Context, query string) ([]Result, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/search", nil)
	if err != nil {
		return nil, fmt.Errorf("create search request: %w", err)
	}

	q := req.URL.Query()
	q.Set("q", query)
	q.Set("format", "json")
	q.Set("engines", "google,bing")
	req.URL.RawQuery = q.Encode()

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("searxng search request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("searxng returned %d", resp.StatusCode)
	}
	if resp.ContentLength > maxResponseBytes {
		return nil, fmt.Errorf("parse searxng response: Content-Length %d exceeds %d bytes", resp.ContentLength, maxResponseBytes)
	}

	results, err := decodeResponse(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("parse searxng response: %w", err)
	}

	log.Printf("searxng returned %d results for %q", len(results), query)
	return results, nil
}

func decodeResponse(r io.Reader) ([]Result, error) {
	limited := &io.LimitedReader{R: r, N: maxResponseBytes + 1}
	decoder := json.NewDecoder(limited)
	decoder.UseNumber()

	results, err := decodeResponseObject(decoder)
	if limited.N == 0 {
		return nil, fmt.Errorf("response exceeds %d bytes", maxResponseBytes)
	}
	if err != nil {
		return nil, err
	}

	if _, err := decoder.Token(); limited.N == 0 {
		return nil, fmt.Errorf("response exceeds %d bytes", maxResponseBytes)
	} else if err == nil {
		return nil, fmt.Errorf("unexpected data after response object")
	} else if err != io.EOF {
		return nil, err
	}
	return results, nil
}

func decodeResponseObject(decoder *json.Decoder) ([]Result, error) {
	if err := expectDelimiter(decoder, '{'); err != nil {
		return nil, fmt.Errorf("response object: %w", err)
	}

	var results []Result
	resultsSeen := false
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("response field name has type %T", token)
		}
		if name != "results" {
			if err := skipValue(decoder); err != nil {
				return nil, fmt.Errorf("field %q: %w", name, err)
			}
			continue
		}
		if resultsSeen {
			return nil, fmt.Errorf("duplicate results field")
		}
		resultsSeen = true
		results, err = decodeResults(decoder)
		if err != nil {
			return nil, err
		}
	}
	if err := expectDelimiter(decoder, '}'); err != nil {
		return nil, fmt.Errorf("response object: %w", err)
	}
	return results, nil
}

func decodeResults(decoder *json.Decoder) ([]Result, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token == nil {
		return nil, nil
	}
	if token != json.Delim('[') {
		return nil, fmt.Errorf("results: expected array, got %v", token)
	}

	var results []Result
	seenURLs := make(map[string]bool)
	decodedResults := 0
	aggregateBytes := 0
	for decoder.More() {
		decodedResults++
		if decodedResults > maxDecodedResults {
			return nil, fmt.Errorf("results exceed %d items", maxDecodedResults)
		}

		result, err := decodeResult(decoder, &aggregateBytes)
		if err != nil {
			return nil, fmt.Errorf("result %d: %w", decodedResults, err)
		}
		if result.URL == "" || seenURLs[result.URL] || len(results) >= maxReturnedResults {
			continue
		}
		seenURLs[result.URL] = true

		results = append(results, Result{
			Title:   result.Title,
			URL:     result.URL,
			Snippet: result.Content,
		})
	}
	if err := expectDelimiter(decoder, ']'); err != nil {
		return nil, fmt.Errorf("results: %w", err)
	}
	return results, nil
}

func decodeResult(decoder *json.Decoder, aggregateBytes *int) (searxngResult, error) {
	token, err := decoder.Token()
	if err != nil {
		return searxngResult{}, err
	}
	if token == nil {
		return searxngResult{}, nil
	}
	if token != json.Delim('{') {
		return searxngResult{}, fmt.Errorf("expected object, got %v", token)
	}

	var result searxngResult
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return searxngResult{}, err
		}
		name, ok := token.(string)
		if !ok {
			return searxngResult{}, fmt.Errorf("field name has type %T", token)
		}

		var target *string
		var limit int
		switch name {
		case "title":
			target, limit = &result.Title, maxTitleBytes
		case "url":
			target, limit = &result.URL, maxURLBytes
		case "content":
			target, limit = &result.Content, maxContentBytes
		default:
			if err := skipValue(decoder); err != nil {
				return searxngResult{}, fmt.Errorf("field %q: %w", name, err)
			}
			continue
		}

		value, err := decodeBoundedString(decoder, name, limit, aggregateBytes)
		if err != nil {
			return searxngResult{}, err
		}
		*target = value
	}
	if err := expectDelimiter(decoder, '}'); err != nil {
		return searxngResult{}, err
	}
	return result, nil
}

func decodeBoundedString(decoder *json.Decoder, name string, limit int, aggregateBytes *int) (string, error) {
	token, err := decoder.Token()
	if err != nil {
		return "", err
	}
	if token == nil {
		return "", nil
	}
	value, ok := token.(string)
	if !ok {
		return "", fmt.Errorf("field %q: expected string, got %v", name, token)
	}
	if len(value) > limit {
		return "", fmt.Errorf("field %q exceeds %d bytes", name, limit)
	}
	if len(value) > maxAggregateResultBytes-*aggregateBytes {
		return "", fmt.Errorf("result fields exceed %d aggregate bytes", maxAggregateResultBytes)
	}
	*aggregateBytes += len(value)
	return value, nil
}

func skipValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok || (delimiter != '{' && delimiter != '[') {
		return nil
	}

	depth := 1
	for depth > 0 {
		token, err = decoder.Token()
		if err != nil {
			return err
		}
		delimiter, ok = token.(json.Delim)
		if !ok {
			continue
		}
		switch delimiter {
		case '{', '[':
			depth++
			if depth > maxJSONDepth {
				return fmt.Errorf("JSON nesting exceeds %d levels", maxJSONDepth)
			}
		case '}', ']':
			depth--
		}
	}
	return nil
}

func expectDelimiter(decoder *json.Decoder, want json.Delim) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != want {
		return fmt.Errorf("expected %q, got %v", want, token)
	}
	return nil
}
