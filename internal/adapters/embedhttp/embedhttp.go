// Package embedhttp is the ports.Embedder adapter for an OpenAI-compatible
// embeddings endpoint: a local runtime (Ollama, LM Studio, llama.cpp) or a
// hosted gateway (spec S3 §6.2).
//
// Request: POST {base_url}/embeddings with {"model": ..., "input": [texts]}.
// Answer: {"data": [{"embedding": [floats], "index": i}, ...]}; the vectors
// are ordered by index. Verified on 2026-12-06 against primary documentation:
// the OpenAI API reference page "Create embeddings"
// (developers.openai.com, embeddings/create: input is a string or an array
// of strings, at most 2048 items, empty strings are refused, data[].embedding
// is a float array by default, data[].index is the position in the input) and
// the Ollama page "OpenAI compatibility" (docs.ollama.com/api/openai-
// compatibility: /v1/embeddings accepts input as a string or an array of
// strings). LM Studio and llama.cpp were not checked against their own
// documentation; they are covered only as OpenAI-compatible. The adapter sends neither
// encoding_format (float is the default everywhere) nor dimensions (only some
// hosted models accept it), so every OpenAI-compatible runtime sees the same
// minimal body.
//
// The endpoint rules (loopback guard, remote permission, no redirects, no
// cookies, own transport, capped body, safe error token) are those of
// providerhttp, shared with the reflection provider. The adapter never logs
// and never returns the texts, the vectors or the credential.
package embedhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/providerhttp"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// DefaultTimeout bounds one Embed call when Config.Timeout is zero.
const DefaultTimeout = 60 * time.Second

// Response cap. A float in a JSON array takes at most bytesPerValue bytes
// ("-1.2345678901234567e-05," is 24), so one answer of n texts is capped at
// n*MaxVectorDim*bytesPerValue plus responseOverhead: 6.9 MB for a batch of
// 32, 55 MB for the largest batch of 256 at the largest dimension. A larger
// body is EmbedderBadResponse.
const (
	bytesPerValue    = 26
	responseOverhead = 64 << 10
)

// probeText is the text of the one probe request that learns the dimension
// when Config.Dim is zero. It carries no record text.
const probeText = "dimension probe"

// Config is everything the adapter needs. The caller resolves the credential.
type Config struct {
	// BaseURL is the API root, for example http://127.0.0.1:11434/v1.
	BaseURL string
	// Model is the provider's model name and names the space.
	Model string
	// APIKey is the resolved credential; required for a remote endpoint.
	APIKey string
	// AllowRemote permits a non-loopback BaseURL (https only).
	AllowRemote bool
	// Dim fixes the dimension; zero learns it from one probe request.
	Dim int
	// Timeout bounds one call; zero selects DefaultTimeout.
	Timeout time.Duration
	// HTTPClient replaces the transport in tests; the adapter applies its
	// own redirect policy and timeout to a copy.
	HTTPClient *http.Client
}

// Embedder implements ports.Embedder.
type Embedder struct {
	target string
	model  string
	apiKey string
	client *http.Client

	mu    sync.Mutex
	space domain.VectorSpace
	probe *probeFlight
}

// probeFlight is the one probe request in flight; waiters share its result.
type probeFlight struct {
	done  chan struct{}
	space domain.VectorSpace
	err   error
}

var _ ports.Embedder = (*Embedder)(nil)

// New validates cfg and builds the adapter without a network call. Every
// refusal is a *ports.EmbedderError (blocked, or unauthorized for a missing
// credential of a remote endpoint).
func New(cfg Config) (*Embedder, error) {
	model := strings.TrimSpace(cfg.Model)
	if model == "" || model != cfg.Model || len(model) > domain.MaxVectorModelLength {
		return nil, blocked("model is required, at most 200 bytes, without surrounding space")
	}
	if cfg.Dim < 0 || cfg.Dim > domain.MaxVectorDim {
		return nil, blocked("dim must be between 1 and 8192, or 0 to probe")
	}
	if cfg.Timeout < 0 {
		return nil, blocked("timeout must not be negative")
	}
	base, err := providerhttp.ParseEndpoint(cfg.BaseURL, cfg.AllowRemote, "record text")
	if err != nil {
		return nil, embedderError(err)
	}
	if err := checkAPIKey(cfg.APIKey, base.Loopback); err != nil {
		return nil, err
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	e := &Embedder{
		target: base.WithPath("/embeddings"),
		model:  cfg.Model,
		apiKey: cfg.APIKey,
		client: providerhttp.NewClient(cfg.HTTPClient, timeout, base.Loopback),
	}
	if cfg.Dim > 0 {
		e.space = e.spaceOf(cfg.Dim)
	}
	return e, nil
}

func checkAPIKey(key string, loopback bool) error {
	if key == "" {
		if !loopback {
			return &ports.EmbedderError{Kind: ports.EmbedderUnauthorized,
				Message: "an api key is required for a remote endpoint; store it as secret embeddings/api_key"}
		}
		return nil
	}
	for _, r := range key {
		if r < 0x21 || r == 0x7f {
			return &ports.EmbedderError{Kind: ports.EmbedderUnauthorized,
				Message: "the api key contains whitespace or control characters"}
		}
	}
	return nil
}

func (e *Embedder) spaceOf(dim int) domain.VectorSpace {
	return domain.VectorSpace{Model: e.model, Dim: dim, Metric: domain.VectorMetricCosine, Normalised: true}
}

// Space implements ports.Embedder. It answers without a request once the
// dimension is known (configured, learned by a probe or by a successful
// Embed). Otherwise one probe request is sent; concurrent callers share it.
// A caller whose ctx ends stops waiting with EmbedderUnavailable while the
// probe goes on for the others (bounded by the client timeout). A failed
// probe is not remembered: the next call probes again.
func (e *Embedder) Space(ctx context.Context) (domain.VectorSpace, error) {
	e.mu.Lock()
	if !e.space.IsZero() {
		space := e.space
		e.mu.Unlock()
		return space, nil
	}
	flight := e.probe
	if flight == nil {
		flight = &probeFlight{done: make(chan struct{})}
		e.probe = flight
		go e.runProbe(context.WithoutCancel(ctx), flight)
	}
	e.mu.Unlock()
	select {
	case <-flight.done:
		return flight.space, flight.err
	case <-ctx.Done():
		return domain.VectorSpace{}, &ports.EmbedderError{Kind: ports.EmbedderUnavailable,
			Message: "stopped waiting for the dimension probe", Err: ctx.Err()}
	}
}

// runProbe sends the probe and publishes its result to every waiter.
func (e *Embedder) runProbe(ctx context.Context, flight *probeFlight) {
	vectors, err := e.post(ctx, []string{probeText}, 0)
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case err != nil:
		flight.err = err
	default:
		flight.space, flight.err = e.learnLocked(len(vectors[0]))
	}
	e.probe = nil
	close(flight.done)
}

// learnLocked remembers dim as the space dimension; a dimension that
// contradicts the one already known is EmbedderMisconfigured.
func (e *Embedder) learnLocked(dim int) (domain.VectorSpace, error) {
	if e.space.IsZero() {
		e.space = e.spaceOf(dim)
	}
	if e.space.Dim != dim {
		return domain.VectorSpace{}, &ports.EmbedderError{Kind: ports.EmbedderMisconfigured,
			Message: fmt.Sprintf("provider returned dimension %d, the space has %d", dim, e.space.Dim)}
	}
	return e.space, nil
}

// Embed implements ports.Embedder with exactly one request. While the
// dimension is unknown the answer's shared dimension is accepted and
// remembered, so no separate probe is sent.
func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 || len(texts) > ports.MaxEmbedBatch {
		return nil, blocked(fmt.Sprintf("a batch holds 1 to %d texts", ports.MaxEmbedBatch))
	}
	for _, text := range texts {
		if strings.TrimSpace(text) == "" {
			return nil, blocked("a text of the batch is empty")
		}
	}
	e.mu.Lock()
	dim := e.space.Dim
	e.mu.Unlock()
	vectors, err := e.post(ctx, texts, dim)
	if err != nil || dim != 0 {
		return vectors, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.learnLocked(len(vectors[0])); err != nil {
		return nil, err
	}
	return vectors, nil
}

type embedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embedResponse struct {
	Data []struct {
		Embedding []float64 `json:"embedding"`
		Index     *int      `json:"index"`
	} `json:"data"`
}

type errorBody struct {
	Error struct {
		Type json.RawMessage `json:"type"`
		Code json.RawMessage `json:"code"`
	} `json:"error"`
}

// post sends one request and returns normalised vectors in input order.
// wantDim 0 accepts any dimension shared by every vector (the probe).
func (e *Embedder) post(ctx context.Context, texts []string, wantDim int) ([][]float32, error) {
	body, err := json.Marshal(embedRequest{Model: e.model, Input: texts})
	if err != nil {
		return nil, blocked("could not encode the provider request")
	}
	got, err := providerhttp.Post(ctx, e.client, providerhttp.Request{
		Target:  e.target,
		Headers: e.headers(),
		Body:    body,
		MaxBody: int64(len(texts))*domain.MaxVectorDim*bytesPerValue + responseOverhead,
		TokenOf: func(data []byte) string { return unlessEchoed(errorToken(data), texts) },
	})
	if err != nil {
		return nil, embedderError(err)
	}
	return decode(got, len(texts), wantDim)
}

func (e *Embedder) headers() http.Header {
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")
	if e.apiKey != "" {
		headers.Set("Authorization", "Bearer "+e.apiKey)
	}
	return headers
}

// decode checks count, order, dimension and values and normalises.
func decode(got providerhttp.Answer, count, wantDim int) ([][]float32, error) {
	var envelope embedResponse
	if err := json.Unmarshal(got.Body, &envelope); err != nil {
		return nil, badResponse(got.Status, "response is not an embeddings list")
	}
	if len(envelope.Data) != count {
		return nil, badResponse(got.Status, fmt.Sprintf("response holds %d vectors for %d texts", len(envelope.Data), count))
	}
	items := envelope.Data
	for i := range items {
		if items[i].Index == nil {
			fallback := i
			items[i].Index = &fallback
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return *items[i].Index < *items[j].Index })
	out := make([][]float32, count)
	dim := wantDim
	for i, item := range items {
		if *item.Index != i {
			return nil, badResponse(got.Status, "response indexes do not match the input positions")
		}
		if dim == 0 {
			dim = len(item.Embedding)
			if dim < 1 || dim > domain.MaxVectorDim {
				return nil, badResponse(got.Status, "response vector dimension is out of range")
			}
		}
		if len(item.Embedding) != dim {
			if wantDim != 0 {
				return nil, &ports.EmbedderError{Kind: ports.EmbedderMisconfigured, Status: got.Status,
					Message: fmt.Sprintf("provider returned dimension %d, the space has %d", len(item.Embedding), dim)}
			}
			return nil, badResponse(got.Status, "response vectors differ in dimension")
		}
		vector, err := normalise(item.Embedding)
		if err != nil {
			return nil, badResponse(got.Status, err.Error())
		}
		out[i] = vector
	}
	return out, nil
}

// normalise returns values scaled to unit length, refusing non-finite values
// and a zero vector.
func normalise(values []float64) ([]float32, error) {
	var sum float64
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, errors.New("response vector holds a non-finite value")
		}
		sum += value * value
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsInf(norm, 0) || math.IsNaN(norm) {
		return nil, errors.New("response vector has zero or unbounded length")
	}
	out := make([]float32, len(values))
	for i, value := range values {
		out[i] = float32(value / norm)
	}
	return out, nil
}

func errorToken(data []byte) string {
	var body errorBody
	if json.Unmarshal(data, &body) != nil {
		return ""
	}
	if code := providerhttp.StringToken(body.Error.Code); providerhttp.SafeToken(code) != "" {
		return code
	}
	return providerhttp.StringToken(body.Error.Type)
}

// unlessEchoed drops a token that occurs in one of the texts.
func unlessEchoed(token string, texts []string) string {
	needle := strings.ToLower(token)
	if needle == "" {
		return ""
	}
	for _, text := range texts {
		if strings.Contains(strings.ToLower(text), needle) {
			return ""
		}
	}
	return token
}

// embedderError maps a *providerhttp.Error onto *ports.EmbedderError.
func embedderError(err error) error {
	var shared *providerhttp.Error
	if !errors.As(err, &shared) {
		return &ports.EmbedderError{Kind: ports.EmbedderUnavailable, Message: "provider call failed", Err: err}
	}
	return &ports.EmbedderError{Kind: ports.EmbedderErrorKind(shared.Kind), Status: shared.Status,
		Message: shared.Message, Err: shared.Err}
}

func blocked(message string) error {
	return &ports.EmbedderError{Kind: ports.EmbedderBlocked, Message: message}
}

func badResponse(status int, message string) error {
	return &ports.EmbedderError{Kind: ports.EmbedderBadResponse, Status: status, Message: message}
}

// APIKeyEnv is the environment variable that supplies the secret
// config.EmbeddingsAPIKeySecret ("embeddings/api_key").
const APIKeyEnv = "BRAIN_SECRET_EMBEDDINGS_API_KEY"

// ResolveAPIKey returns the credential that reference names: "" for an empty
// reference, the secret named secretName for "$keychain", and an error for a
// literal value (refused, never echoed). A missing secret is an
// EmbedderUnauthorized error that names the secret, not its value.
func ResolveAPIKey(ctx context.Context, secrets ports.SecretStore, reference, secretName string) (string, error) {
	switch strings.TrimSpace(reference) {
	case "":
		return "", nil
	case "$keychain":
	default:
		return "", blocked("api_key must be empty or $keychain; a literal key is refused")
	}
	missing := "secret " + secretName + " is missing or unreadable; store it with `brain secret set " + secretName +
		"` or the environment variable " + APIKeyEnv
	if secrets == nil {
		return "", &ports.EmbedderError{Kind: ports.EmbedderUnauthorized, Message: missing}
	}
	value, err := secrets.Get(ctx, secretName)
	if err != nil || value == "" {
		return "", &ports.EmbedderError{Kind: ports.EmbedderUnauthorized, Message: missing, Err: err}
	}
	return value, nil
}
