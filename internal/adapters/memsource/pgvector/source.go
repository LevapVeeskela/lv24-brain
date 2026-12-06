// Package pgvector implements the pgvector memory source: a read-only native
// source that imports the rows of one PostgreSQL table through a column
// mapping (spec S3 §4.2, decisions before WP3 and WP4).
//
// Behavior contract:
//   - Settings: host, port, database, user and sslmode in the shape of
//     postgres-schema (internal/adapters/pgread); "schema" (default public),
//     "table", "idcolumn" and "textcolumn" (required); optional
//     "titlecolumn", "authorcolumn", "labelscolumn", "createdcolumn",
//     "updatedcolumn", "urlcolumn", "vectorcolumn"; "metric" (cosine, dot,
//     l2; default cosine), "model" and "normalised" describe the vectors. The
//     password is the secret "password" (conn/<id>/password). There is no
//     free-text WHERE.
//   - Names must match [A-Za-z_][A-Za-z0-9_]* (at most 63 bytes). They are
//     folded to lower case, as PostgreSQL folds unquoted names, and then
//     quoted, so a table created with a quoted mixed-case name cannot be
//     addressed. The collection of the item ids is "<schema>.<table>" in lower
//     case.
//   - Column types are checked in the catalog before any row is read: id
//     smallint, integer, bigint, uuid, text or varchar; text text or varchar;
//     title, author and url text or varchar; labels text[], varchar[] or
//     jsonb (a JSON array of strings); times timestamptz or timestamp (a
//     timestamp without time zone is read as UTC); a missing column or
//     another type is refused with ErrUnknownLayout.
//   - Every read runs in its own session with default_transaction_read_only,
//     a read-only transaction that is verified, and a 30 s statement timeout;
//     columns are always named (never SELECT *), values are parameters.
//   - Item: kind memory; external id "pgvector:<schema>.<table>:<id>" with
//     the id as PostgreSQL prints it (uuid lower-case, integers in decimal).
//     A row with a refused id, a NULL or blank text or a text over
//     memmap.MaxTextBytes is skipped and counted.
//   - Incremental: with updatedcolumn a pass reads in (updated, id) keyset
//     order, strictly inside the pass. A finished pass stores its highest
//     updated time K; the next pass reads rows whose updated is NULL or at
//     least K - UpdatedOverlap, so NULL-updated rows are read on every pass
//     and a row updated in the boundary instant or committed late (within
//     the overlap) is not lost; rows in the window are emitted again
//     unchanged. The column must only grow and be set by the writer: a time
//     moved backwards past the window is not seen. Without updatedcolumn the
//     keyset is the id and a finished pass starts over on the next run (the
//     table has no change marker). Deletes are never emitted.
//   - Ids whose text form is over MaxIDBytes are skipped by the query, so a
//     cursor never holds one. sslmode=disable is accepted only for a
//     loopback host.
//   - Vectors: a column of the pgvector type vector(N): the space is "model"
//     with N dimensions and the configured metric. A vector without a
//     dimension, halfvec, sparsevec, bit or no model report the zero space.
//     The vector is read as text ("[1,2,3]") and parsed here, so no pgvector
//     Go dependency is needed.
package pgvector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/adapters/pgread"
	"github.com/levapveeskela/lv24-brain/internal/adapters/providerhttp"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "pgvector"
	// DefaultReadLimit applies when ReadRequest.Limit <= 0.
	DefaultReadLimit = 100
	// MaxReadLimit bounds the items of one batch.
	MaxReadLimit = 500
	// MaxRowsPerRead bounds the rows one batch scans.
	MaxRowsPerRead = 5000
	// MaxPageRows bounds one query.
	MaxPageRows = 500
	// ProbeRows is how many rows from the start of a pass decide, in payload
	// mode, whether the payload carries the text key.
	ProbeRows = 5
	// Stream is the one checkpoint stream.
	Stream = "rows"
	// SupportedLayout names the supported layout in errors and docs.
	SupportedLayout = "pgvector mapped table (id smallint/integer/bigint/uuid/text/varchar, text text/varchar, vector(N))"

	checkpointVersion = 1
	maxIdentifier     = 63
	maxCursorBytes    = 4096
)

// ErrUnknownLayout marks a table whose mapped columns are missing or have
// unsupported types.
var ErrUnknownLayout = errors.New("pgvector: unknown layout")

var identifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Descriptor returns the static provider description.
func Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Memory (PostgreSQL pgvector)",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			AuthModes:   []domain.AuthMode{domain.AuthBasic},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields: []domain.ConfigField{
			{Key: "host", Label: "Host", Required: true, Help: "PostgreSQL host name or IP address (TCP only)."},
			{Key: "port", Label: "Port", Help: "TCP port; default 5432."},
			{Key: "database", Label: "Database", Required: true},
			{Key: "user", Label: "User", Required: true, Help: "A role with read access to the table only."},
			{Key: "password", Label: "Password", Required: true, Secret: true, Help: "Set with brain connection secret set."},
			{Key: "sslmode", Label: "SSL mode", Help: "verify-full (default), verify-ca, require or disable."},
			{Key: "schema", Label: "Schema", Help: "Schema of the table (default public)."},
			{Key: "table", Label: "Table", Required: true},
			{Key: "idcolumn", Label: "Id column", Required: true, Help: "smallint, integer, bigint, uuid, text or varchar."},
			{Key: "textcolumn", Label: "Text column", Required: true, Help: "text or varchar."},
			{Key: "titlecolumn", Label: "Title column"},
			{Key: "authorcolumn", Label: "Author column"},
			{Key: "labelscolumn", Label: "Labels column", Help: "text[], varchar[] or a jsonb array of strings."},
			{Key: "createdcolumn", Label: "Created column", Help: "timestamptz or timestamp (read as UTC)."},
			{Key: "updatedcolumn", Label: "Updated column", Help: "timestamptz or timestamp; enables reading only changed rows."},
			{Key: "urlcolumn", Label: "URL column"},
			{Key: "vectorcolumn", Label: "Vector column", Help: "A pgvector vector(N) column."},
			{Key: "metric", Label: "Vector metric", Help: "cosine (default), dot or l2."},
			{Key: "model", Label: "Vector model", Help: "Embedding model of the stored vectors; empty means the vector space is unknown."},
			{Key: "normalised", Label: "Unit vectors", Help: "true when the vectors are unit length (default false)."},
		},
		Backends:     []domain.Backend{domain.BackendNative},
		Streams:      []string{Stream},
		PersonalData: true,
	}
}

// presetDescriptor is the descriptor a preset connection is validated with:
// the text comes from the preset's payload mapping, so textcolumn is not
// required.
func presetDescriptor() domain.SourceDescriptor {
	descriptor := Descriptor()
	for index := range descriptor.ConfigFields {
		if descriptor.ConfigFields[index].Key == "textcolumn" {
			descriptor.ConfigFields[index].Required = false
		}
	}
	return descriptor
}

// Preset reads the memory fields from a JSON payload column with a fixed
// mapping (the mem0 preset) and names the provider of the item ids.
type Preset struct {
	Provider      string
	PayloadColumn string
	Mapping       memmap.PayloadMapping
}

// Stats counts what the source read and skipped since it was created.
type Stats struct {
	Queries     int `json:"queries"`
	Rows        int `json:"rows"`
	Items       int `json:"items"`
	MissingText int `json:"missingText"`
	BadEncoding int `json:"badEncoding"`
	TooLong     int `json:"tooLong"`
	BadID       int `json:"badId"`
}

// Source reads one mapped table.
type Source struct {
	connection domain.Connection
	provider   string
	settings   tableSettings
	mapping    *memmap.PayloadMapping
	vectors    memmap.VectorSettings
	metric     domain.VectorMetric
	backend    Backend

	mu     sync.Mutex
	stats  Stats
	layout *layout
}

// tableSettings are the validated, lower-cased names.
type tableSettings struct {
	schema, table, id, text, payload                  string
	title, author, labels, created, updated, url, vec string
}

// NewSource validates the connection and binds the source to a PostgreSQL
// backend. It opens no connection.
func NewSource(conn domain.Connection, credentials ports.CredentialProvider) (*Source, error) {
	return newSource(conn, credentials, nil, nil)
}

// NewPreset binds a payload-mode source. conn is a pgvector connection
// (provider "pgvector") whose textcolumn and other field columns are unset.
func NewPreset(conn domain.Connection, credentials ports.CredentialProvider, preset Preset) (*Source, error) {
	return newSource(conn, credentials, nil, &preset)
}

// NewSourceWith binds the source to backend instead of a database (tests and
// fakes). preset may be nil.
func NewSourceWith(conn domain.Connection, backend Backend, preset *Preset) (*Source, error) {
	if backend == nil {
		return nil, domain.NewValidationError("pgvector.backend", "is required")
	}
	return newSource(conn, nil, backend, preset)
}

func newSource(conn domain.Connection, credentials ports.CredentialProvider, backend Backend, preset *Preset) (*Source, error) {
	descriptor := Descriptor()
	if preset != nil {
		descriptor = presetDescriptor()
	}
	if err := descriptor.ValidateConnection(conn); err != nil {
		return nil, err
	}
	endpoint, err := pgread.ParseEndpoint(conn.Settings, "pgvector")
	if err != nil {
		return nil, err
	}
	if err := pgread.ValidateBaseURL(conn.BaseURL, endpoint, "pgvector"); err != nil {
		return nil, err
	}
	if endpoint.SSLMode == "disable" && !providerhttp.IsLoopbackHost(endpoint.Host) {
		return nil, domain.NewValidationError("pgvector.sslmode", "disable is allowed only for a loopback host; use verify-full (recommended), verify-ca or require")
	}
	settings, err := parseTable(conn.Settings, preset)
	if err != nil {
		return nil, err
	}
	vectors, err := memmap.ParseVectorSettings(conn.Settings, "pgvector")
	if err != nil {
		return nil, err
	}
	metric := vectors.Metric
	if metric == "" {
		metric = domain.VectorMetricCosine
	}
	provider := Name
	var mapping *memmap.PayloadMapping
	if preset != nil {
		if err := domain.ValidateProvider("pgvector.preset", preset.Provider); err != nil {
			return nil, err
		}
		if err := preset.Mapping.Validate("pgvector"); err != nil {
			return nil, err
		}
		provider = preset.Provider
		copied := preset.Mapping
		mapping = &copied
	}
	if backend == nil {
		if credentials == nil {
			return nil, domain.NewValidationError("pgvector.credentials", "is required")
		}
		backend = &pgBackend{endpoint: endpoint, connectionID: conn.ID, credentials: credentials}
	}
	return &Source{connection: conn, provider: provider, settings: settings, mapping: mapping, vectors: vectors, metric: metric, backend: backend}, nil
}

func parseTable(settings map[string]string, preset *Preset) (tableSettings, error) {
	name := func(key string, required bool) (string, error) {
		raw := strings.TrimSpace(settings[key])
		if raw == "" {
			if required {
				return "", domain.NewValidationError("pgvector."+key, "is required")
			}
			return "", nil
		}
		if len(raw) > maxIdentifier || !identifierPattern.MatchString(raw) {
			return "", domain.NewValidationError("pgvector."+key, "must match [A-Za-z_][A-Za-z0-9_]* (at most 63 bytes)")
		}
		return strings.ToLower(raw), nil
	}
	var out tableSettings
	var err error
	fields := []struct {
		key      string
		required bool
		target   *string
	}{
		{"schema", false, &out.schema}, {"table", true, &out.table}, {"idcolumn", true, &out.id},
		{"textcolumn", preset == nil, &out.text}, {"titlecolumn", false, &out.title}, {"authorcolumn", false, &out.author},
		{"labelscolumn", false, &out.labels}, {"createdcolumn", false, &out.created}, {"updatedcolumn", false, &out.updated},
		{"urlcolumn", false, &out.url}, {"vectorcolumn", false, &out.vec},
	}
	for _, field := range fields {
		if *field.target, err = name(field.key, field.required); err != nil {
			return tableSettings{}, err
		}
	}
	if out.schema == "" {
		out.schema = "public"
	}
	if preset != nil {
		for _, key := range []string{"textcolumn", "titlecolumn", "authorcolumn", "labelscolumn", "createdcolumn", "urlcolumn"} {
			if strings.TrimSpace(settings[key]) != "" {
				return tableSettings{}, domain.NewValidationError("pgvector."+key, "is fixed by the "+preset.Provider+" preset")
			}
		}
		column := strings.ToLower(strings.TrimSpace(preset.PayloadColumn))
		if len(column) > maxIdentifier || !identifierPattern.MatchString(column) {
			return tableSettings{}, domain.NewValidationError("pgvector.preset", "payload column must be an identifier")
		}
		out.payload = column
	}
	return out, nil
}

// Descriptor returns the provider description.
func (s *Source) Descriptor() domain.SourceDescriptor { return Descriptor() }

// Provider is the provider name of the item ids ("pgvector" or the preset's).
func (s *Source) Provider() string { return s.provider }

// Collection is the collection part of the item ids: "<schema>.<table>".
func (s *Source) Collection() string { return s.settings.schema + "." + s.settings.table }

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

// Check opens a verified read-only session and validates the table layout.
// It reads no row.
func (s *Source) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.backend.Ping(ctx); err != nil {
		return err
	}
	_, err := s.loadLayout(ctx, true)
	return err
}

// checkpoint is the keyset cursor stored opaquely by the host.
type checkpoint struct {
	Collection string  `json:"collection"`
	Mode       string  `json:"mode"`
	After      *Cursor `json:"after,omitempty"`
	// Since is the highest updated key read by the previous finished pass
	// (updated mode); the next pass starts UpdatedOverlap before it.
	Since   string `json:"since,omitempty"`
	Done    bool   `json:"done,omitempty"`
	Probing bool   `json:"probing,omitempty"`
	Probed  int    `json:"probed,omitempty"`
}

func (s *Source) mode() string {
	if s.settings.updated != "" {
		return "updated"
	}
	return "id"
}

func (s *Source) loadCheckpoint(stored map[string]domain.Checkpoint) (checkpoint, error) {
	fresh := checkpoint{Collection: s.Collection(), Mode: s.mode(), Probing: s.mapping != nil}
	raw, ok := stored[Stream]
	if !ok {
		return fresh, nil
	}
	if raw.Stream != Stream || raw.Version != checkpointVersion {
		return checkpoint{}, domain.NewValidationError("pgvector.checkpoint", "unsupported stream or version")
	}
	var cursor checkpoint
	if err := json.Unmarshal(raw.Data, &cursor); err != nil || cursor.Probed < 0 {
		return checkpoint{}, domain.NewValidationError("pgvector.checkpoint", "is invalid")
	}
	if cursor.Collection != s.Collection() || cursor.Mode != s.mode() {
		// Another table or mapping: start over.
		return fresh, nil
	}
	if len(cursor.Since) > 64 || cursor.Since != "" && s.mode() != "updated" {
		return checkpoint{}, domain.NewValidationError("pgvector.checkpoint", "cursor is invalid")
	}
	if cursor.Done {
		// A finished pass: start a new one; in updated mode from the
		// overlap window before the previous pass's highest updated time.
		fresh.Since = cursor.Since
		return fresh, nil
	}
	if after := cursor.After; after != nil && (len(after.ID) > maxCursorBytes || len(after.Key) > 64 || (s.mode() == "updated") != (after.Key != "")) {
		return checkpoint{}, domain.NewValidationError("pgvector.checkpoint", "cursor is invalid")
	}
	return cursor, nil
}

func encodeCheckpoint(cursor checkpoint) (domain.Checkpoint, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return domain.Checkpoint{}, fmt.Errorf("encode pgvector checkpoint: %w", err)
	}
	return domain.Checkpoint{Stream: Stream, Version: checkpointVersion, Data: data}, nil
}

// Read returns the next batch. See the package doc.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != s.connection.Provider {
		return ports.ReadBatch{}, domain.NewValidationError("pgvector.connection", "does not match source connection")
	}
	cursor, err := s.loadCheckpoint(req.Checkpoints)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	current, err := s.loadLayout(ctx, false)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultReadLimit
	}
	limit = min(limit, MaxReadLimit)
	items := make([]domain.Item, 0, limit)
	exhausted := false
	query := current.query
	query.Since = cursor.Since
	for scanned := 0; len(items) < limit && scanned < MaxRowsPerRead; {
		page := min(limit-len(items), MaxPageRows)
		s.count(func(st *Stats) { st.Queries++ })
		rows, err := s.backend.Rows(ctx, query, cursor.After, page)
		if err != nil {
			return ports.ReadBatch{}, err
		}
		for _, row := range rows {
			scanned++
			cursor.After = &Cursor{Key: row.Key, ID: row.ID}
			item, recognised := s.mapRow(row)
			switch {
			case item != nil:
				items = append(items, *item)
				cursor.Probing, cursor.Probed = false, 0
			case recognised:
				cursor.Probing, cursor.Probed = false, 0
			case cursor.Probing:
				cursor.Probed++
			}
		}
		exhausted = len(rows) < page
		if cursor.Probing && (cursor.Probed >= ProbeRows || exhausted && cursor.Probed > 0) {
			return ports.ReadBatch{}, fmt.Errorf("%w: table %q: none of the first rows has a string payload key %q (supported: %s)", ErrUnknownLayout, s.Collection(), s.mapping.Text, SupportedLayout)
		}
		if exhausted {
			break
		}
	}
	if exhausted {
		cursor = finishPass(cursor)
	}
	encoded, err := encodeCheckpoint(cursor)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	return ports.ReadBatch{Items: items, Checkpoints: []domain.Checkpoint{encoded}, More: !exhausted}, nil
}

// finishPass marks a pass done. In updated mode the next pass starts from the
// highest updated key read (the last row, as rows come in key order); a pass
// that read only NULL-updated rows or nothing keeps the previous key. Inside a
// pass the keyset stays strict; the overlap applies only between passes.
func finishPass(cursor checkpoint) checkpoint {
	if cursor.Mode == "updated" && cursor.After != nil && cursor.After.Key != "" && cursor.After.Key != nullKey {
		cursor.Since = cursor.After.Key
	}
	cursor.Done, cursor.After = true, nil
	cursor.Probing, cursor.Probed = false, 0
	return cursor
}

// nullKey is the key of a row whose updated column is NULL.
const nullKey = "-infinity"

// mapRow maps one row. It returns the item, or nil and whether the row was
// recognised (a usable text whose id was refused).
func (s *Source) mapRow(row Row) (*domain.Item, bool) {
	s.count(func(st *Stats) { st.Rows++ })
	fields, outcome := s.fields(row)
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
	externalID, ok := memmap.ExternalID(s.provider, s.Collection(), row.ID)
	if !ok {
		s.count(func(st *Stats) { st.BadID++ })
		return nil, true
	}
	item := memmap.Item(s.connection, externalID, fields)
	s.count(func(st *Stats) { st.Items++ })
	return &item, true
}

func (s *Source) fields(row Row) (memmap.Fields, memmap.Outcome) {
	if row.Text == nil && row.TextBytes > memmap.MaxTextBytes {
		return memmap.Fields{}, memmap.OutcomeTooLong
	}
	if s.mapping != nil {
		values := map[string]json.RawMessage{}
		for key, value := range row.Payload {
			values[key] = value
		}
		if row.Text != nil {
			encoded, _ := json.Marshal(*row.Text)
			values[s.mapping.Text] = encoded
		} else {
			delete(values, s.mapping.Text)
		}
		return s.mapping.Map(values)
	}
	if row.Text == nil || strings.TrimSpace(*row.Text) == "" {
		return memmap.Fields{}, memmap.OutcomeMissingText
	}
	if !memmap.TextOK(*row.Text) {
		return memmap.Fields{}, memmap.OutcomeBadEncoding
	}
	fields := memmap.Fields{Text: *row.Text, Title: deref(row.Title), Author: deref(row.Author), URL: deref(row.URL), CreatedAt: row.Created, UpdatedAt: row.Updated}
	if row.Labels != nil {
		fields.Labels = memmap.StringList(json.RawMessage(*row.Labels))
	}
	return fields, memmap.OutcomeItem
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

var (
	_ ports.Source       = (*Source)(nil)
	_ ports.VectorSource = (*Source)(nil)
)
