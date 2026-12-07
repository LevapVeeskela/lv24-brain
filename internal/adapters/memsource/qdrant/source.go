// Package qdrant implements the qdrant memory source: a read-only native
// source that imports the points of one Qdrant collection over the Qdrant
// REST API (spec S3 §4.2).
//
// API verified on 2026-12-06 against the primary reference (api.qdrant.tech:
// "Scroll points", "Retrieve points", "Get collection details", "Retrieve
// instance details"; qdrant.tech/documentation "Points" and "Collections";
// the qdrant/qdrant source types ScrollRequestInternal, CollectionInfo,
// VectorParams). Supported: Qdrant REST API 1.x (the reference documents
// v1.19). Only these read endpoints are called, never any write:
//
//	GET  /                                       server version (Check)
//	GET  /collections/{collection}               vector config (layout, space)
//	POST /collections/{collection}/points/scroll paged read, by point id
//	POST /collections/{collection}/points        retrieve vectors by ids
//	POST /collections/{collection}/points/count  exact point count (verify)
//
// The POST endpoints are reads that take their query in a JSON body.
//
// Behavior contract:
//   - Settings: "collection" (required); "textkey" (payload key of the memory
//     text, default "text"); optional "titlekey", "authorkey", "labelskey",
//     "createdkey", "updatedkey", "urlkey"; "idkey" (a payload key holding a
//     stable foreign id instead of the point id); "vectorname" (a named dense
//     vector); "model" and "normalised" describe the vectors. The API key is
//     the optional secret "apikey" (conn/<id>/apikey), sent as the "api-key"
//     header and never logged. BaseURL defaults to http://localhost:6333; it
//     must be https, or http on a loopback host.
//   - Item: kind memory; external id "qdrant:<collection>:<id>" where <id> is
//     the point id (an unsigned integer in decimal, or a UUID in lower-case
//     hyphenated form) or the idkey value. A point without a usable text
//     (absent, not a string, blank, NUL, invalid UTF-8, over
//     memmap.MaxTextBytes) or with a refused id is skipped and counted.
//   - idkey must be unique per collection: within one page only the first
//     point of an id is emitted and the others are counted as DuplicateID.
//   - Oversized answers: a scroll page over MaxBodyBytes is asked again with
//     half the page size, down to one point; a single point that is still too
//     large is stepped over without payload and vector (its id and the next
//     offset only) and counted as TooLong. Retrieve in Vectors halves the
//     same way; an id whose single answer is too large gets no vector.
//   - Incremental: the scroll offset is the checkpoint inside a pass; Qdrant
//     has no change marker, so a finished pass starts over on the next run
//     and every live point is emitted again (unchanged items keep their
//     hash). Deletes are never emitted.
//   - Unknown layout: an answer without the documented fields, a server whose
//     major version is not 1, or a pass whose first ProbePoints points carry
//     no string text key is refused with ErrUnknownLayout.
//   - Vectors: the space is "model" with the size and distance of the
//     collection's (named) dense vector (Cosine->cosine, Dot->dot,
//     Euclid->l2). Without a model, with Manhattan, multi-vectors, sparse-only
//     collections or a missing named vector the space is the zero space.
package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/adapters/providerhttp"
	"github.com/levapveeskela/lv24-brain/internal/connectors"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "qdrant"
	// DefaultBaseURL is the local Qdrant HTTP port.
	DefaultBaseURL = "http://localhost:6333"
	// DefaultReadLimit applies when ReadRequest.Limit <= 0.
	DefaultReadLimit = 100
	// MaxReadLimit bounds the items of one batch.
	MaxReadLimit = 500
	// MaxPointsPerRead bounds the points one batch scans, so a collection
	// of skipped points still returns control with an advanced checkpoint.
	MaxPointsPerRead = 5000
	// MaxPageSize bounds one scroll request.
	MaxPageSize = 64
	// MaxBodyBytes caps one response body.
	MaxBodyBytes = 32 << 20
	// ProbePoints is how many points from the start of a pass decide whether
	// the payload carries the text key.
	ProbePoints = 5
	// Stream is the one checkpoint stream.
	Stream = "points"
	// SupportedAPI names the supported API in errors and docs.
	SupportedAPI = "Qdrant REST API 1.x"

	checkpointVersion = 1
	vectorChunk       = 64
	requestTimeout    = 30 * time.Second
)

// ErrUnknownLayout marks an answer or a collection this source does not
// understand.
var ErrUnknownLayout = errors.New("qdrant: unknown layout")

var collectionPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

// Descriptor returns the static provider description.
func Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Memory (Qdrant)",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			AuthModes:   []domain.AuthMode{domain.AuthNone, domain.AuthToken},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields: []domain.ConfigField{
			{Key: "collection", Label: "Collection", Required: true, Help: "Qdrant collection name."},
			{Key: "textkey", Label: "Text key", Help: "Payload key holding the memory text (default text)."},
			{Key: "titlekey", Label: "Title key", Help: "Optional payload key holding a title."},
			{Key: "authorkey", Label: "Author key", Help: "Optional payload key holding the author."},
			{Key: "labelskey", Label: "Labels key", Help: "Optional payload key holding a string or a list of strings."},
			{Key: "createdkey", Label: "Created key", Help: "Optional payload key holding an RFC 3339 or Unix time."},
			{Key: "updatedkey", Label: "Updated key", Help: "Optional payload key holding an RFC 3339 or Unix time."},
			{Key: "urlkey", Label: "URL key", Help: "Optional payload key holding an http(s) link."},
			{Key: "idkey", Label: "Id key", Help: "Optional payload key holding a stable id used instead of the point id."},
			{Key: "vectorname", Label: "Vector name", Help: "Name of the dense vector when the collection uses named vectors."},
			{Key: "model", Label: "Vector model", Help: "Embedding model of the stored vectors; empty means the vector space is unknown."},
			{Key: "normalised", Label: "Unit vectors", Help: "true when the vectors are unit length (default false; Qdrant normalises Cosine vectors on upload)."},
			{Key: "apikey", Label: "API key", Secret: true, Help: "Optional; set with brain connection secret set."},
		},
		Backends:     []domain.Backend{domain.BackendNative},
		Streams:      []string{Stream},
		PersonalData: true,
	}
}

// Preset fixes the payload mapping and the provider name of the item ids
// (the mem0 preset). Settings may then only add "idkey".
type Preset struct {
	Provider string
	Mapping  memmap.PayloadMapping
}

// Stats counts what the source read and skipped since it was created.
type Stats struct {
	Requests    int `json:"requests"`
	Points      int `json:"points"`
	Items       int `json:"items"`
	MissingText int `json:"missingText"`
	BadEncoding int `json:"badEncoding"`
	TooLong     int `json:"tooLong"`
	BadID       int `json:"badId"`
	DuplicateID int `json:"duplicateId"`
}

// Source reads one Qdrant collection.
type Source struct {
	connection  domain.Connection
	provider    string
	collection  string
	mapping     memmap.PayloadMapping
	vectorName  string
	vectors     memmap.VectorSettings
	baseURL     string
	credentials ports.CredentialProvider
	client      *http.Client
	http        *connectors.HTTP

	mu    sync.Mutex
	stats Stats
}

// NewSource validates the connection and binds the source. It makes no
// request. credentials may be nil when the server needs no API key.
func NewSource(conn domain.Connection, credentials ports.CredentialProvider, client *http.Client) (*Source, error) {
	return newSource(conn, credentials, client, nil)
}

// NewPreset binds a source whose mapping and item provider come from preset.
// conn is a qdrant connection (provider "qdrant").
func NewPreset(conn domain.Connection, credentials ports.CredentialProvider, client *http.Client, preset Preset) (*Source, error) {
	return newSource(conn, credentials, client, &preset)
}

func newSource(conn domain.Connection, credentials ports.CredentialProvider, client *http.Client, preset *Preset) (*Source, error) {
	if err := Descriptor().ValidateConnection(conn); err != nil {
		return nil, err
	}
	collection := strings.TrimSpace(conn.Settings["collection"])
	if !collectionPattern.MatchString(collection) {
		return nil, domain.NewValidationError("qdrant.collection", "must be 1 to 255 characters of letters, digits, '_', '.' or '-'")
	}
	provider, mapping, err := mappingFor(conn.Settings, preset)
	if err != nil {
		return nil, err
	}
	vectors, err := memmap.ParseVectorSettings(conn.Settings, "qdrant")
	if err != nil {
		return nil, err
	}
	baseURL, err := sourceBaseURL(conn.BaseURL)
	if err != nil {
		return nil, err
	}
	if client == nil {
		client = &http.Client{Timeout: requestTimeout}
	}
	cloned := *client
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Source{
		connection:  conn,
		provider:    provider,
		collection:  collection,
		mapping:     mapping,
		vectorName:  strings.TrimSpace(conn.Settings["vectorname"]),
		vectors:     vectors,
		baseURL:     baseURL,
		credentials: credentials,
		client:      &cloned,
		http:        connectors.NewHTTP(connectors.HTTPOptions{Client: &cloned, MaxBodyBytes: MaxBodyBytes}),
	}, nil
}

// setMaxBodyBytes replaces the response cap (tests use a small one).
func (s *Source) setMaxBodyBytes(limit int64) {
	s.http = connectors.NewHTTP(connectors.HTTPOptions{Client: s.client, MaxBodyBytes: limit})
}

// errTooLarge marks an answer over the response cap; the caller asks for less.
var errTooLarge = errors.New("qdrant: answer over the response size cap")

func mappingFor(settings map[string]string, preset *Preset) (string, memmap.PayloadMapping, error) {
	key := func(name string) string { return strings.TrimSpace(settings[name]) }
	if preset != nil {
		for _, name := range []string{"textkey", "titlekey", "authorkey", "labelskey", "createdkey", "updatedkey", "urlkey"} {
			if key(name) != "" {
				return "", memmap.PayloadMapping{}, domain.NewValidationError("qdrant."+name, "is fixed by the "+preset.Provider+" preset")
			}
		}
		mapping := preset.Mapping
		mapping.ID = key("idkey")
		if err := domain.ValidateProvider("qdrant.preset", preset.Provider); err != nil {
			return "", memmap.PayloadMapping{}, err
		}
		return preset.Provider, mapping, mapping.Validate("qdrant")
	}
	mapping := memmap.PayloadMapping{
		ID: key("idkey"), Text: key("textkey"), Title: key("titlekey"), Author: key("authorkey"),
		URL: key("urlkey"), Labels: key("labelskey"), Created: key("createdkey"), Updated: key("updatedkey"),
	}
	if mapping.Text == "" {
		mapping.Text = "text"
	}
	return Name, mapping, mapping.Validate("qdrant")
}

// sourceBaseURL applies the network-source rule: https, or http only for a
// loopback host; no credentials, query or fragment.
func sourceBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = DefaultBaseURL
	}
	parsed, err := url.Parse(raw)
	invalid := err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != ""
	if invalid || !(parsed.Scheme == "https" || parsed.Scheme == "http" && providerhttp.IsLoopbackHost(parsed.Hostname())) {
		return "", domain.NewValidationError("qdrant.baseUrl", "must be an https URL without credentials, query or fragment; http is allowed only for loopback hosts")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	return parsed.String(), nil
}

// Descriptor returns the provider description.
func (s *Source) Descriptor() domain.SourceDescriptor { return Descriptor() }

// Provider is the provider name of the item ids ("qdrant" or the preset's).
func (s *Source) Provider() string { return s.provider }

// Collection is the collection part of the item ids.
func (s *Source) Collection() string { return s.collection }

// Stats returns a copy of the counters.
func (s *Source) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func (s *Source) count(update func(*Stats)) {
	s.mu.Lock()
	update(&s.stats)
	s.mu.Unlock()
}

// Check reads the server version and the collection configuration. It reads
// no point.
func (s *Source) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var root struct {
		Version *string `json:"version"`
	}
	if err := s.get(ctx, "", &root); err != nil {
		return err
	}
	if root.Version == nil || !supportedVersion(*root.Version) {
		return s.unknown("the server does not report a 1.x version")
	}
	_, err := s.collectionInfo(ctx)
	return err
}

func supportedVersion(version string) bool {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	major, _, _ := strings.Cut(version, ".")
	return major == "1"
}

func (s *Source) unknown(reason string) error {
	return fmt.Errorf("%w: collection %q: %s (supported: %s)", ErrUnknownLayout, s.collection, reason, SupportedAPI)
}

// get performs a read-only GET of base+path.
func (s *Source) get(ctx context.Context, path string, out any) error {
	header, key, err := s.header(ctx)
	if err != nil {
		return err
	}
	s.count(func(st *Stats) { st.Requests++ })
	if err := s.http.GetJSON(ctx, s.baseURL+path, header, out); err != nil {
		return s.requestError(ctx, err, key)
	}
	return nil
}

// post performs one of the read-only POST queries.
func (s *Source) post(ctx context.Context, path string, body, out any) error {
	header, key, err := s.header(ctx)
	if err != nil {
		return err
	}
	s.count(func(st *Stats) { st.Requests++ })
	if err := s.http.PostJSON(ctx, s.baseURL+path, header, body, out); err != nil {
		if errors.Is(err, connectors.ErrBodyTooLarge) && ctx.Err() == nil {
			return errTooLarge
		}
		return s.requestError(ctx, err, key)
	}
	return nil
}

func (s *Source) header(ctx context.Context) (http.Header, string, error) {
	header := http.Header{"Accept": {"application/json"}}
	if s.credentials == nil {
		return header, "", nil
	}
	key, err := s.credentials.Get(ctx, s.connection.ID, "apikey")
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return header, "", nil
	case err != nil:
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, "", ctxErr
		}
		return nil, "", fmt.Errorf("qdrant: read the apikey credential: %s", connectors.SanitizeError(err))
	}
	key = strings.TrimSpace(key)
	if key != "" {
		header.Set("api-key", key)
	}
	return header, key, nil
}

// requestError keeps context errors and never renders a body or the key.
func (s *Source) requestError(ctx context.Context, err error, key string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var status *connectors.HTTPStatusError
	if errors.As(err, &status) {
		switch status.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("qdrant: %s: check the apikey secret", connectors.SanitizeError(err, key))
		case http.StatusNotFound:
			return fmt.Errorf("qdrant: collection %q or endpoint not found (%s)", s.collection, connectors.SanitizeError(err, key))
		}
	}
	if strings.Contains(err.Error(), "decode response") {
		return s.unknown("the answer is not the documented JSON")
	}
	return fmt.Errorf("qdrant: %s", connectors.SanitizeError(err, key))
}

func (s *Source) collectionPath(suffix string) string {
	return "/collections/" + url.PathEscape(s.collection) + suffix
}

// collectionInfo reads GET /collections/{collection} and returns the raw
// vectors configuration.
func (s *Source) collectionInfo(ctx context.Context) (json.RawMessage, error) {
	var answer struct {
		Result *struct {
			Config *struct {
				Params *struct {
					Vectors json.RawMessage `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	if err := s.get(ctx, s.collectionPath(""), &answer); err != nil {
		return nil, err
	}
	if answer.Result == nil || answer.Result.Config == nil || answer.Result.Config.Params == nil {
		return nil, s.unknown("the collection answer has no result.config.params")
	}
	return answer.Result.Config.Params.Vectors, nil
}

// checkpoint is the cursor stored opaquely by the host.
type checkpoint struct {
	Collection string          `json:"collection"`
	Offset     json.RawMessage `json:"offset,omitempty"`
	Done       bool            `json:"done,omitempty"`
	Probing    bool            `json:"probing,omitempty"`
	Probed     int             `json:"probed,omitempty"`
}

func (s *Source) loadCheckpoint(stored map[string]domain.Checkpoint) (checkpoint, error) {
	fresh := checkpoint{Collection: s.collection, Probing: true}
	raw, ok := stored[Stream]
	if !ok {
		return fresh, nil
	}
	if raw.Stream != Stream || raw.Version != checkpointVersion {
		return checkpoint{}, domain.NewValidationError("qdrant.checkpoint", "unsupported stream or version")
	}
	var cursor checkpoint
	if err := json.Unmarshal(raw.Data, &cursor); err != nil || cursor.Probed < 0 {
		return checkpoint{}, domain.NewValidationError("qdrant.checkpoint", "is invalid")
	}
	if cursor.Collection != s.collection || cursor.Done {
		// Another collection, or a finished pass: start a new pass.
		return fresh, nil
	}
	if len(cursor.Offset) > 0 {
		if _, ok := canonicalPointID(cursor.Offset); !ok {
			return checkpoint{}, domain.NewValidationError("qdrant.checkpoint", "offset is invalid")
		}
	}
	return cursor, nil
}

func encodeCheckpoint(cursor checkpoint) (domain.Checkpoint, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return domain.Checkpoint{}, fmt.Errorf("encode qdrant checkpoint: %w", err)
	}
	return domain.Checkpoint{Stream: Stream, Version: checkpointVersion, Data: data}, nil
}

// point is one scrolled or retrieved point.
type point struct {
	ID      json.RawMessage            `json:"id"`
	Payload map[string]json.RawMessage `json:"payload"`
	Vector  json.RawMessage            `json:"vector"`
}

type scrollAnswer struct {
	Result *struct {
		Points         *[]point        `json:"points"`
		NextPageOffset json.RawMessage `json:"next_page_offset"`
	} `json:"result"`
}

// Read returns the next batch of the current pass. See the package doc.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != s.connection.Provider {
		return ports.ReadBatch{}, domain.NewValidationError("qdrant.connection", "does not match source connection")
	}
	cursor, err := s.loadCheckpoint(req.Checkpoints)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	if _, err := s.collectionInfo(ctx); err != nil {
		return ports.ReadBatch{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultReadLimit
	}
	limit = min(limit, MaxReadLimit)
	items := make([]domain.Item, 0, limit)
	pageCap := MaxPageSize
	for scanned := 0; len(items) < limit && scanned < MaxPointsPerRead && !cursor.Done; {
		size := min(limit-len(items), pageCap)
		page, next, err := s.scroll(ctx, cursor.Offset, size)
		if errors.Is(err, errTooLarge) {
			if size > 1 {
				// Ask again for half as many points; keep the smaller page for
				// the rest of this read.
				pageCap = size / 2
				continue
			}
			// One point is over the cap on its own: step over it.
			next, err = s.stepOver(ctx, cursor.Offset)
			if err != nil {
				return ports.ReadBatch{}, err
			}
			scanned++
			s.count(func(st *Stats) { st.Points++; st.TooLong++ })
			cursor.Probing, cursor.Probed = false, 0
			cursor.Offset = next
			cursor.Done = next == nil
			continue
		}
		if err != nil {
			return ports.ReadBatch{}, err
		}
		if len(page) == 0 && next != nil {
			return ports.ReadBatch{}, s.unknown("an empty scroll page names a next offset")
		}
		seen := map[string]bool{}
		for _, p := range page {
			scanned++
			if s.duplicateInPage(p, seen) {
				continue
			}
			if item, recognised := s.mapPoint(p); item != nil {
				items = append(items, *item)
				cursor.Probing, cursor.Probed = false, 0
			} else if recognised {
				cursor.Probing, cursor.Probed = false, 0
			} else if cursor.Probing {
				cursor.Probed++
			}
		}
		if cursor.Probing && (cursor.Probed >= ProbePoints || next == nil && cursor.Probed > 0) {
			return ports.ReadBatch{}, s.unknown(fmt.Sprintf("none of the first points has a string payload key %q", s.mapping.Text))
		}
		cursor.Offset = next
		cursor.Done = next == nil
	}
	encoded, err := encodeCheckpoint(cursor)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	return ports.ReadBatch{Items: items, Checkpoints: []domain.Checkpoint{encoded}, More: !cursor.Done}, nil
}

// scroll reads one page from offset (nil = the start) and returns the next
// offset (nil at the end).
func (s *Source) scroll(ctx context.Context, offset json.RawMessage, limit int) ([]point, json.RawMessage, error) {
	body := map[string]any{"limit": limit, "with_payload": s.mapping.Keys(), "with_vector": false}
	if len(offset) > 0 {
		body["offset"] = offset
	}
	var answer scrollAnswer
	if err := s.post(ctx, s.collectionPath("/points/scroll"), body, &answer); err != nil {
		return nil, nil, err
	}
	if answer.Result == nil || answer.Result.Points == nil {
		return nil, nil, s.unknown("the scroll answer has no result.points")
	}
	next := bytes.TrimSpace(answer.Result.NextPageOffset)
	if len(next) == 0 || bytes.Equal(next, []byte("null")) {
		return *answer.Result.Points, nil, nil
	}
	if _, ok := canonicalPointID(next); !ok {
		return nil, nil, s.unknown("next_page_offset is not a point id")
	}
	return *answer.Result.Points, json.RawMessage(bytes.Clone(next)), nil
}

// stepOver reads one point at offset without payload and vector, so only its
// id and the next offset come back, and returns the next offset.
func (s *Source) stepOver(ctx context.Context, offset json.RawMessage) (json.RawMessage, error) {
	body := map[string]any{"limit": 1, "with_payload": false, "with_vector": false}
	if len(offset) > 0 {
		body["offset"] = offset
	}
	var answer scrollAnswer
	if err := s.post(ctx, s.collectionPath("/points/scroll"), body, &answer); err != nil {
		if errors.Is(err, errTooLarge) {
			return nil, s.unknown("a point without payload and vector is over the response cap")
		}
		return nil, err
	}
	if answer.Result == nil || answer.Result.Points == nil {
		return nil, s.unknown("the scroll answer has no result.points")
	}
	next := bytes.TrimSpace(answer.Result.NextPageOffset)
	if len(next) == 0 || bytes.Equal(next, []byte("null")) {
		return nil, nil
	}
	if _, ok := canonicalPointID(next); !ok {
		return nil, s.unknown("next_page_offset is not a point id")
	}
	return json.RawMessage(bytes.Clone(next)), nil
}

// duplicateInPage reports a point whose idkey value was already seen in the
// page (idkey must be unique per collection); it is counted, not emitted.
func (s *Source) duplicateInPage(p point, seen map[string]bool) bool {
	if s.mapping.ID == "" {
		return false
	}
	id, ok := s.mapping.IDValue(p.Payload)
	if !ok {
		return false
	}
	if seen[id] {
		s.count(func(st *Stats) { st.Points++; st.DuplicateID++ })
		return true
	}
	seen[id] = true
	return false
}

// mapPoint maps one point. It returns the item, or nil and whether the point
// was recognised (a usable text whose id was refused).
func (s *Source) mapPoint(p point) (*domain.Item, bool) {
	s.count(func(st *Stats) { st.Points++ })
	fields, outcome := s.mapping.Map(p.Payload)
	switch outcome {
	case memmap.OutcomeMissingText:
		s.count(func(st *Stats) { st.MissingText++ })
		return nil, false
	case memmap.OutcomeBadEncoding:
		s.count(func(st *Stats) { st.BadEncoding++ })
		return nil, false
	case memmap.OutcomeTooLong:
		s.count(func(st *Stats) { st.TooLong++ })
		return nil, true
	}
	externalID, ok := s.externalID(p)
	if !ok {
		s.count(func(st *Stats) { st.BadID++ })
		return nil, true
	}
	item := memmap.Item(s.connection, externalID, fields)
	s.count(func(st *Stats) { st.Items++ })
	return &item, true
}

// externalID is the item id of a point: the idkey value, or the canonical
// point id.
func (s *Source) externalID(p point) (string, bool) {
	foreign, ok := "", false
	if s.mapping.ID != "" {
		foreign, ok = s.mapping.IDValue(p.Payload)
	} else {
		foreign, ok = canonicalPointID(p.ID)
	}
	if !ok {
		return "", false
	}
	return memmap.ExternalID(s.provider, s.collection, foreign)
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}$`)

// canonicalPointID reads a Qdrant point id: an unsigned 64-bit integer
// (decimal) or a UUID (lower-case, hyphenated).
func canonicalPointID(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", false
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return "", false
		}
		return canonicalUUID(text)
	}
	value, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil {
		return "", false
	}
	return strconv.FormatUint(value, 10), true
}

func canonicalUUID(text string) (string, bool) {
	text = strings.ToLower(strings.TrimSpace(text))
	if !uuidPattern.MatchString(text) {
		return "", false
	}
	hex := strings.ReplaceAll(text, "-", "")
	return hex[0:8] + "-" + hex[8:12] + "-" + hex[12:16] + "-" + hex[16:20] + "-" + hex[20:32], true
}

// pointIDValue turns a canonical foreign id back into the JSON id Qdrant
// expects.
func pointIDValue(foreign string) (any, bool) {
	if value, err := strconv.ParseUint(foreign, 10, 64); err == nil && strconv.FormatUint(value, 10) == foreign {
		return value, true
	}
	if canonical, ok := canonicalUUID(foreign); ok && canonical == foreign {
		return foreign, true
	}
	return nil, false
}

var (
	_ ports.Source       = (*Source)(nil)
	_ ports.VectorSource = (*Source)(nil)
)
