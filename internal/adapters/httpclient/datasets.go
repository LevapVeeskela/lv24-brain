package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Dataset jobs on the server (S6 §8): create, inspect, cancel and delete a
// job, mint a single-use download link and stream the archive through it,
// read and set the caller's dataset consent.

// DatasetJobCreate is the body of POST /v1/datasets. Nil pointers let the
// server choose (validation 10 %, strict on).
type DatasetJobCreate struct {
	Scope             domain.DatasetJobScope `json:"scope,omitempty"`
	Recipe            string                 `json:"recipe"`
	Format            domain.DatasetFormat   `json:"format,omitempty"`
	Filter            domain.DatasetFilter   `json:"filter"`
	Seed              int64                  `json:"seed,omitempty"`
	ValidationPercent *int                   `json:"validationPercent,omitempty"`
	Strict            *bool                  `json:"strict,omitempty"`
	KeepRejected      bool                   `json:"keepRejected,omitempty"`
	DryRun            bool                   `json:"dryRun,omitempty"`
	// Reason is sent as X-Access-Reason (needed for an org job when
	// access.require_reason is on); it is not part of the body.
	Reason string `json:"-"`
}

// DatasetLink is a single-use download link. URL is a server path that
// carries the link; it is a credential and must not be logged.
type DatasetLink struct {
	URL       string    `json:"url"`
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// DatasetConsent is the caller's consent and the server's consent policy.
type DatasetConsent struct {
	Consent            domain.DatasetConsent `json:"consent"`
	RequireUserConsent *bool                 `json:"requireUserConsent,omitempty"`
}

// CreateDatasetJob queues a job.
func (c *Client) CreateDatasetJob(ctx context.Context, request DatasetJobCreate) (domain.DatasetJob, error) {
	var job domain.DatasetJob
	if request.Reason == "" {
		err := c.do(ctx, http.MethodPost, "/v1/datasets", nil, request, &job)
		return job, err
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return job, fmt.Errorf("httpclient: encode request: %w", err)
	}
	headers := map[string]string{"Content-Type": "application/json", "Accept": "application/json", "X-Access-Reason": request.Reason}
	response, err := c.sendDataset(ctx, http.MethodPost, "/v1/datasets", nil, func() io.Reader { return bytes.NewReader(raw) }, headers, true)
	if err != nil {
		return job, err
	}
	defer func() { _ = response.Body.Close() }()
	if err := c.decodeLimited(response.Body, &job); err != nil {
		return job, fmt.Errorf("httpclient: POST /v1/datasets: %w", err)
	}
	return job, nil
}

// ListDatasetJobs lists the caller's jobs; all lists every job (superadmin).
func (c *Client) ListDatasetJobs(ctx context.Context, all bool, limit int) ([]domain.DatasetJob, error) {
	query := url.Values{}
	if all {
		query.Set("all", "true")
	}
	if limit > 0 {
		query.Set("limit", fmt.Sprint(limit))
	}
	var body struct {
		Items []domain.DatasetJob `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/datasets", query, nil, &body)
	return body.Items, err
}

// GetDatasetJob returns one job.
func (c *Client) GetDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error) {
	var job domain.DatasetJob
	err := c.do(ctx, http.MethodGet, "/v1/datasets/"+url.PathEscape(id), nil, nil, &job)
	return job, err
}

// CancelDatasetJob cancels a queued or running job.
func (c *Client) CancelDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error) {
	var job domain.DatasetJob
	err := c.do(ctx, http.MethodPost, "/v1/datasets/"+url.PathEscape(id)+"/cancel", nil, nil, &job)
	return job, err
}

// DeleteDatasetJob deletes a job and its files.
func (c *Client) DeleteDatasetJob(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/datasets/"+url.PathEscape(id), nil, nil, nil)
}

// CreateDatasetLink mints a single-use download link for a succeeded job.
func (c *Client) CreateDatasetLink(ctx context.Context, id string) (DatasetLink, error) {
	var link DatasetLink
	err := c.do(ctx, http.MethodPost, "/v1/datasets/"+url.PathEscape(id)+"/download-link", nil, nil, &link)
	return link, err
}

// DownloadDataset streams the archive of link into dst and returns the bytes
// written. The link is the only credential: no Authorization header is sent,
// and the link never appears in an error. A used, expired or foreign link is
// domain.ErrNotFound.
func (c *Client) DownloadDataset(ctx context.Context, link DatasetLink, dst io.Writer) (int64, error) {
	path, query, err := datasetLinkPath(link.URL)
	if err != nil {
		return 0, err
	}
	response, err := c.sendDataset(ctx, http.MethodGet, path, query, nil, map[string]string{"Accept": "application/zip, application/json"}, false)
	if err != nil {
		return 0, err
	}
	defer func() { _ = response.Body.Close() }()
	written, err := io.Copy(dst, response.Body)
	if err != nil {
		return written, c.transportError(ctx, http.MethodGet, path, err, query.Get("link"))
	}
	return written, nil
}

// datasetLinkPath splits a link URL from CreateDatasetLink into its path and
// query; only a server path under /v1/datasets/ is accepted, so a link can
// never send the client to another host.
func datasetLinkPath(raw string) (string, url.Values, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/v1/datasets/") ||
		!strings.HasSuffix(parsed.Path, "/download") || parsed.Query().Get("link") == "" {
		return "", nil, domain.NewValidationError("datasetLink.url", "is not a dataset download path")
	}
	return parsed.Path, parsed.Query(), nil
}

// GetDatasetConsent returns the caller's consent.
func (c *Client) GetDatasetConsent(ctx context.Context) (DatasetConsent, error) {
	var consent DatasetConsent
	err := c.do(ctx, http.MethodGet, "/v1/datasets/consent", nil, nil, &consent)
	return consent, err
}

// SetDatasetConsent sets the caller's consent.
func (c *Client) SetDatasetConsent(ctx context.Context, consent domain.DatasetConsent) (DatasetConsent, error) {
	var out DatasetConsent
	err := c.do(ctx, http.MethodPut, "/v1/datasets/consent", nil, map[string]any{"consent": consent}, &out)
	return out, err
}

// sendDataset sends one request with extra headers on the long-running
// client. authenticated adds the bearer token and retries once after a 401
// when a refresher is configured; body is rebuilt for the retry. Errors
// never carry the link of a download path (its query is not echoed).
func (c *Client) sendDataset(ctx context.Context, method, path string, query url.Values, body func() io.Reader, headers map[string]string, authenticated bool) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	secret := query.Get("link")
	token := ""
	if authenticated {
		var err error
		if token, err = c.bearerToken(ctx); err != nil {
			return nil, err
		}
	}
	send := func(token string) (*http.Response, error) {
		endpoint := c.baseURL + path
		if len(query) > 0 {
			endpoint += "?" + query.Encode()
		}
		var reader io.Reader
		if body != nil {
			reader = body()
		}
		request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return nil, fmt.Errorf("httpclient: build request: %w", err)
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		if c.engineVersion != "" {
			request.Header.Set(EngineVersionHeader, c.engineVersion)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := c.connectorHTTPClient.Do(request)
		if err != nil {
			redactWith := token
			if secret != "" {
				redactWith = secret
			}
			return nil, c.transportError(ctx, method, path, err, redactWith)
		}
		return response, nil
	}
	response, err := send(token)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusUnauthorized && authenticated && c.refresher != nil {
		_ = response.Body.Close()
		fresh, refreshErr := c.refreshAccessToken(ctx, token)
		if refreshErr != nil || fresh == "" {
			return nil, fmt.Errorf("httpclient: %s %s: %w", method, path, ErrUnauthorized)
		}
		token = fresh
		if response, err = send(token); err != nil {
			return nil, err
		}
	}
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		return response, nil
	}
	defer func() { _ = response.Body.Close() }()
	payload, readErr := io.ReadAll(io.LimitReader(response.Body, maxErrorBytes+1))
	if readErr != nil {
		return nil, &APIError{StatusCode: response.StatusCode}
	}
	if secret != "" {
		payload = bytes.ReplaceAll(payload, []byte(secret), []byte("***"))
	}
	return nil, c.responseError(method, path, response.StatusCode, payload, token)
}
