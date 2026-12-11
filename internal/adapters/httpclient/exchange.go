package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/exchange"
)

// LvEF export and import through the server (POST /v1/export, POST
// /v1/import, S4 §10). Both stream: the archive is never held in memory,
// and both use the long-running client (an export or import of a large
// store takes longer than the default request timeout).

// ErrExportIncomplete means the server cut the export stream: the bytes
// received are not a complete archive and must be discarded.
var ErrExportIncomplete = errors.New("httpclient: export incomplete")

// ExportOptions are the query parameters of POST /v1/export.
type ExportOptions struct {
	// Scope is me (default), org or user:<id>.
	Scope           string
	ProjectID       string
	Since           time.Time
	IncludeSessions bool
	// Reason is sent as X-Access-Reason (required by the server for another
	// user's private records when access.require_reason is on).
	Reason string
}

// ImportOptions are the query parameters of POST /v1/import.
type ImportOptions struct {
	DryRun         bool
	CreateProjects bool
	// Visibility of the imported records; empty lets the server choose
	// (private).
	Visibility string
}

// ImportIncompleteError is an import the server stopped on a storage error;
// Summary holds what was written before it.
type ImportIncompleteError struct {
	Message string
	Summary exchange.ImportSummary
}

func (e *ImportIncompleteError) Error() string {
	return "httpclient: import incomplete: " + e.Message
}

// ExportResult is what the server reported about a streamed export.
type ExportResult struct {
	// Confirmed is true when the completion trailer arrived and said
	// "complete". Many reverse proxies drop response trailers; without one
	// the archive is only as good as its own verification
	// (exchange.ReadArchive), which the caller must run in any case.
	Confirmed bool
	// Records is the record count of the trailer (0 when unconfirmed).
	Records int
}

// ExportArchive streams the caller's archive into dst. It fails with
// ErrExportIncomplete when the transfer breaks or the server's trailer
// reports anything but "complete"; dst then holds a partial archive the
// caller must discard. A missing trailer is not an error: the caller verifies
// the archive with exchange.ReadArchive (central directory, manifest written
// last, every listed file's size and SHA-256, record counts), which refuses
// every cut stream.
func (c *Client) ExportArchive(ctx context.Context, opts ExportOptions, dst io.Writer) (ExportResult, error) {
	query := url.Values{}
	if opts.Scope != "" {
		query.Set("scope", opts.Scope)
	}
	if opts.ProjectID != "" {
		query.Set("project", opts.ProjectID)
	}
	if !opts.Since.IsZero() {
		query.Set("since", opts.Since.UTC().Format(time.RFC3339))
	}
	if opts.IncludeSessions {
		query.Set("includeSessions", "true")
	}
	headers := map[string]string{}
	if opts.Reason != "" {
		headers["X-Access-Reason"] = opts.Reason
	}
	response, err := c.streamRequest(ctx, "/v1/export", query, nil, headers, true)
	if err != nil {
		return ExportResult{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := io.Copy(dst, response.Body); err != nil {
		return ExportResult{}, fmt.Errorf("%w: %v", ErrExportIncomplete, c.transportError(ctx, http.MethodPost, "/v1/export", err, ""))
	}
	switch status := response.Trailer.Get(exchange.ExportStatusTrailer); status {
	case "":
		return ExportResult{}, nil
	case exchange.ExportComplete:
		records, _ := strconv.Atoi(response.Trailer.Get(exchange.ExportRecordsTrailer))
		return ExportResult{Confirmed: true, Records: records}, nil
	default:
		return ExportResult{}, fmt.Errorf("%w: server reported %q", ErrExportIncomplete, status)
	}
}

// ImportArchive uploads archive and returns the server's summary. A dry run
// writes nothing. archive is read once; it is not retried after a 401.
func (c *Client) ImportArchive(ctx context.Context, opts ImportOptions, archive io.Reader) (exchange.ImportSummary, error) {
	query := url.Values{}
	if opts.DryRun {
		query.Set("dryRun", "true")
	}
	if opts.CreateProjects {
		query.Set("createProjects", "true")
	}
	if opts.Visibility != "" {
		query.Set("visibility", opts.Visibility)
	}
	response, err := c.streamRequest(ctx, "/v1/import", query, archive, nil, false)
	if err != nil {
		return exchange.ImportSummary{}, err
	}
	defer func() { _ = response.Body.Close() }()
	var summary exchange.ImportSummary
	if err := c.decodeLimited(response.Body, &summary); err != nil {
		return exchange.ImportSummary{}, fmt.Errorf("httpclient: POST /v1/import: %w", err)
	}
	return summary, nil
}

func (c *Client) decodeLimited(body io.Reader, out any) error {
	payload, err := io.ReadAll(io.LimitReader(body, c.maxBody+1))
	if err != nil {
		return err
	}
	if int64(len(payload)) > c.maxBody {
		return fmt.Errorf("response exceeds %d bytes", c.maxBody)
	}
	return json.Unmarshal(payload, out)
}

// streamRequest sends one POST and returns a 2xx response with its body
// open. Errors use the client's usual mapping; a 401 is retried once after a
// token refresh only when retry is set (a request without a body).
func (c *Client) streamRequest(ctx context.Context, path string, query url.Values, body io.Reader, headers map[string]string, retry bool) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	token, err := c.bearerToken(ctx)
	if err != nil {
		return nil, err
	}
	response, err := c.sendStream(ctx, path, query, body, headers, token)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusUnauthorized && retry && c.refresher != nil {
		_ = response.Body.Close()
		fresh, refreshErr := c.refreshAccessToken(ctx, token)
		if refreshErr != nil || fresh == "" {
			return nil, fmt.Errorf("httpclient: POST %s: %w", path, ErrUnauthorized)
		}
		token = fresh
		if response, err = c.sendStream(ctx, path, query, body, headers, token); err != nil {
			return nil, err
		}
	}
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		return response, nil
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusInternalServerError && path == "/v1/import" {
		var incomplete struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Result *exchange.ImportSummary `json:"result"`
		}
		if c.decodeLimited(response.Body, &incomplete) == nil && incomplete.Result != nil {
			return nil, &ImportIncompleteError{Message: c.redact(incomplete.Error.Message, token), Summary: *incomplete.Result}
		}
		return nil, &APIError{StatusCode: response.StatusCode}
	}
	payload, readErr := io.ReadAll(io.LimitReader(response.Body, maxErrorBytes+1))
	if readErr != nil {
		return nil, &APIError{StatusCode: response.StatusCode}
	}
	return nil, c.responseError(http.MethodPost, path, response.StatusCode, payload, token)
}

func (c *Client) sendStream(ctx context.Context, path string, query url.Values, body io.Reader, headers map[string]string, token string) (*http.Response, error) {
	endpoint := c.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("httpclient: build request: %w", err)
	}
	request.Header.Set("Accept", exchange.ArchiveContentType+", application/json")
	if body != nil {
		request.Header.Set("Content-Type", exchange.ArchiveContentType)
	}
	if c.engineVersion != "" {
		request.Header.Set(EngineVersionHeader, c.engineVersion)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := c.connectorHTTPClient.Do(request)
	if err != nil {
		return nil, c.transportError(ctx, http.MethodPost, path, err, token)
	}
	return response, nil
}
