// Package mem0 implements the mem0 memory source: a preset that reads the
// stores mem0 writes with mem0's payload mapping over the qdrant, pgvector and
// chroma sources (spec S3 §4.2, decisions before WP3, WP4 and WP8).
//
// Layout verified on 2026-12-06 against the mem0 repository (main branch, as
// indexed by Context7): mem0/memory/main.py (_create_memory writes the
// payload keys "data", "hash", "created_at", "updated_at" (ISO 8601 with an
// offset), "text_lemmatized" and the scope keys "user_id", "agent_id",
// "run_id", plus caller metadata; the memory id is a UUID4),
// mem0/vector_stores/qdrant.py (one unnamed vector per point, payload as
// above, default collection "mem0") and mem0/vector_stores/pgvector.py
// (CREATE TABLE <collection> (id UUID PRIMARY KEY, vector vector(N), payload
// JSONB)). The mem0 Python package version was not pinned by that check.
// Chroma (checked 2026-12-06 against mem0/vector_stores/chroma.py and
// mem0/configs/vector_stores/chroma.py on the main branch): insert calls
// collection.add(ids, embeddings, metadatas=payloads) without documents, so
// the payload above becomes Chroma metadata (text under "data"); the default
// collection_name is "mem0". The chroma source reads no vectors, so over
// chroma the preset reports the unknown space and the sidecar re-embeds.
//
// Mapping: text <- "data"; created/updated <- "created_at"/"updated_at";
// labels "user:<user_id>", "agent:<agent_id>", "run:<run_id>". Title, author
// and URL are not mapped (mem0 does not keep them). Every other payload key is
// ignored. A store whose first points or rows carry no string "data" key is
// refused with the wrapped source's ErrUnknownLayout.
package mem0

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/chroma"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/qdrant"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "mem0"
	// StoreQdrant, StorePgvector and StoreChroma are the values of the
	// "store" setting.
	StoreQdrant   = "qdrant"
	StorePgvector = "pgvector"
	StoreChroma   = "chroma"
	// DefaultCollection is mem0's default collection (Qdrant) or table
	// (pgvector).
	DefaultCollection = "mem0"
)

// Mapping is mem0's payload mapping.
func Mapping() memmap.PayloadMapping {
	return memmap.PayloadMapping{
		Text: "data", Created: "created_at", Updated: "updated_at",
		LabelKeys: []memmap.LabelKey{{Key: "user_id", Prefix: "user:"}, {Key: "agent_id", Prefix: "agent:"}, {Key: "run_id", Prefix: "run:"}},
	}
}

// ChromaMapping is mem0's payload mapping as Chroma metadata: the text under
// "data", the times under "created_at"/"updated_at" and the scope keys as
// labels. Title, author and URL are not mapped.
func ChromaMapping() chroma.Mapping {
	return chroma.Mapping{
		DocumentKey: "data",
		LabelRules:  []chroma.LabelRule{{Key: "user_id", Prefix: "user:"}, {Key: "agent_id", Prefix: "agent:"}, {Key: "run_id", Prefix: "run:"}},
		CreatedKeys: []string{"created_at"},
		UpdatedKeys: []string{"updated_at"},
	}
}

// Descriptor returns the static provider description.
func Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Memory (mem0)",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			AuthModes:   []domain.AuthMode{domain.AuthNone, domain.AuthToken, domain.AuthBasic},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields: []domain.ConfigField{
			{Key: "store", Label: "Store", Required: true, Help: "qdrant, pgvector or chroma: the vector store mem0 writes to."},
			{Key: "collection", Label: "Collection", Help: "mem0 collection_name: the Qdrant or Chroma collection or the PostgreSQL table (default mem0)."},
			{Key: "path", Label: "Chroma directory", Help: "chroma only: absolute path of the Chroma persistence directory (the folder holding chroma.sqlite3)."},
			{Key: "idkey", Label: "Id key", Help: "qdrant only, advanced: payload key holding a stable id used instead of the point id."},
			{Key: "host", Label: "Host", Help: "pgvector only: PostgreSQL host."},
			{Key: "port", Label: "Port", Help: "pgvector only: TCP port; default 5432."},
			{Key: "database", Label: "Database", Help: "pgvector only."},
			{Key: "user", Label: "User", Help: "pgvector only: a role with read access to the table only."},
			{Key: "sslmode", Label: "SSL mode", Help: "pgvector only: verify-full (default), verify-ca, require or disable."},
			{Key: "schema", Label: "Schema", Help: "pgvector only: schema of the table (default public)."},
			{Key: "metric", Label: "Vector metric", Help: "pgvector only: cosine (default; mem0 indexes with cosine), dot or l2."},
			{Key: "model", Label: "Vector model", Help: "Embedding model mem0 was configured with; empty means the vector space is unknown."},
			{Key: "normalised", Label: "Unit vectors", Help: "true when the vectors are unit length (default false)."},
			{Key: "apikey", Label: "API key", Secret: true, Help: "qdrant only, optional; set with brain connection secret set."},
			{Key: "password", Label: "Password", Secret: true, Help: "pgvector only; set with brain connection secret set."},
		},
		Backends: []domain.Backend{domain.BackendNative},
		// Streams stays empty: over chroma the stream names are per
		// collection (dynamic), so the host must not expect a fixed set.
		PersonalData: true,
	}
}

// Source is the mem0 preset over one store source. vectors is nil over
// chroma, whose source reads no vectors.
type Source struct {
	connection domain.Connection
	inner      domain.Connection
	store      string
	source     ports.Source
	vectors    ports.VectorSource
	qdrant     *qdrant.Source
	pgvector   *pgvector.Source
	chroma     *chroma.Source
}

var (
	qdrantKeys   = []string{"collection", "idkey", "model", "normalised"}
	pgvectorKeys = []string{"collection", "host", "port", "database", "user", "sslmode", "schema", "metric", "model", "normalised"}
	chromaKeys   = []string{"collection", "path"}
)

// NewSource validates the connection and binds the preset over the
// configured store. client is used for qdrant (nil = default); it makes no
// request and opens no connection.
func NewSource(conn domain.Connection, credentials ports.CredentialProvider, client *http.Client) (*Source, error) {
	inner, store, err := innerConnection(conn)
	if err != nil {
		return nil, err
	}
	out := &Source{connection: conn, inner: inner, store: store}
	switch store {
	case StoreQdrant:
		out.qdrant, err = qdrant.NewPreset(inner, credentials, client, qdrant.Preset{Provider: Name, Mapping: Mapping()})
		out.source, out.vectors = out.qdrant, out.qdrant
	case StoreChroma:
		out.chroma, err = chroma.NewPreset(inner, time.Now, chroma.Preset{Provider: Name, Mapping: ChromaMapping(), RequireDocument: true})
		out.source = out.chroma
	default:
		out.pgvector, err = pgvector.NewPreset(inner, credentials, pgvectorPreset())
		out.source, out.vectors = out.pgvector, out.pgvector
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// NewWithPgvectorBackend binds a store=pgvector preset to backend instead of
// a database (tests and fakes).
func NewWithPgvectorBackend(conn domain.Connection, backend pgvector.Backend) (*Source, error) {
	inner, store, err := innerConnection(conn)
	if err != nil {
		return nil, err
	}
	if store != StorePgvector {
		return nil, domain.NewValidationError("mem0.store", "must be pgvector for a pgvector backend")
	}
	preset := pgvectorPreset()
	source, err := pgvector.NewSourceWith(inner, backend, &preset)
	if err != nil {
		return nil, err
	}
	return &Source{connection: conn, inner: inner, store: store, source: source, vectors: source, pgvector: source}, nil
}

func pgvectorPreset() pgvector.Preset {
	return pgvector.Preset{Provider: Name, PayloadColumn: "payload", Mapping: Mapping()}
}

// innerConnection validates conn against the mem0 descriptor and builds the
// connection of the wrapped store source: the same id, projects and base
// URL, with only the store's own settings and mem0's fixed column names.
func innerConnection(conn domain.Connection) (domain.Connection, string, error) {
	if err := Descriptor().ValidateConnection(conn); err != nil {
		return domain.Connection{}, "", err
	}
	store := strings.ToLower(strings.TrimSpace(conn.Settings["store"]))
	allowed := qdrantKeys
	switch store {
	case StoreQdrant:
	case StorePgvector:
		allowed = pgvectorKeys
	case StoreChroma:
		allowed = chromaKeys
	default:
		return domain.Connection{}, "", domain.NewValidationError("mem0.store", "must be qdrant, pgvector or chroma")
	}
	settings := map[string]string{}
	for key, value := range conn.Settings {
		if key == "store" || strings.TrimSpace(value) == "" {
			continue
		}
		if !contains(allowed, key) {
			return domain.Connection{}, "", domain.NewValidationError("mem0.settings."+key, "is not a setting of a "+store+" store")
		}
		settings[key] = value
	}
	collection := settings["collection"]
	if collection == "" {
		collection = DefaultCollection
	}
	inner := conn
	inner.Provider = store
	switch store {
	case StorePgvector:
		delete(settings, "collection")
		settings["table"] = collection
		settings["idcolumn"] = "id"
		settings["vectorcolumn"] = "vector"
	case StoreChroma:
		if settings["path"] == "" {
			return domain.Connection{}, "", domain.NewValidationError("mem0.settings.path", "is required for a chroma store")
		}
		settings["collection"] = collection
	default:
		settings["collection"] = collection
	}
	inner.Settings = settings
	return inner, store, nil
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// Descriptor returns the provider description.
func (s *Source) Descriptor() domain.SourceDescriptor { return Descriptor() }

// Store is the wrapped store ("qdrant", "pgvector" or "chroma").
func (s *Source) Store() string { return s.store }

// Stats are the counters of the wrapped store source; one of the two is set.
type Stats struct {
	Store    string          `json:"store"`
	Qdrant   *qdrant.Stats   `json:"qdrant,omitempty"`
	Pgvector *pgvector.Stats `json:"pgvector,omitempty"`
	Chroma   *chroma.Stats   `json:"chroma,omitempty"`
}

// Stats returns the wrapped source's counters.
func (s *Source) Stats() Stats {
	out := Stats{Store: s.store}
	if s.qdrant != nil {
		stats := s.qdrant.Stats()
		out.Qdrant = &stats
	}
	if s.pgvector != nil {
		stats := s.pgvector.Stats()
		out.Pgvector = &stats
	}
	if s.chroma != nil {
		stats := s.chroma.Stats()
		out.Chroma = &stats
	}
	return out
}

// Check delegates to the wrapped store source.
func (s *Source) Check(ctx context.Context) error { return s.source.Check(ctx) }

// Read delegates to the wrapped store source with its connection; the items
// already carry the mem0 provider in their ids and this connection's id.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != Name {
		return ports.ReadBatch{}, domain.NewValidationError("mem0.connection", "does not match source connection")
	}
	req.Connection = s.inner
	return s.source.Read(ctx, req)
}

// VectorSpace delegates to the wrapped store source. Over chroma it is the
// zero (unknown) space, so the host never asks for vectors.
func (s *Source) VectorSpace(ctx context.Context) (domain.VectorSpace, error) {
	if s.vectors == nil {
		return domain.VectorSpace{}, ctx.Err()
	}
	return s.vectors.VectorSpace(ctx)
}

// Vectors delegates to the wrapped store source (ids are mem0:<collection>:<id>).
// Over chroma it returns no vectors.
func (s *Source) Vectors(ctx context.Context, externalIDs []string) ([]domain.ForeignVector, error) {
	if s.vectors == nil {
		return nil, ctx.Err()
	}
	return s.vectors.Vectors(ctx, externalIDs)
}

var (
	_ ports.Source       = (*Source)(nil)
	_ ports.VectorSource = (*Source)(nil)
)
