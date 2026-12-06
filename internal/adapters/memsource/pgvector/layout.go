package pgvector

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Supported column types (pg_type.typname).
var (
	idTypes     = []string{"int2", "int4", "int8", "uuid", "text", "varchar"}
	textTypes   = []string{"text", "varchar"}
	labelTypes  = []string{"_text", "_varchar", "jsonb"}
	timeTypes   = []string{"timestamptz", "timestamp"}
	jsonTypes   = []string{"jsonb", "json"}
	vectorTypes = []string{"vector"}
)

// layout is the validated table: the query of every read and the vector
// dimension (0 = no usable vector column).
type layout struct {
	query Query
	dim   int
}

// loadLayout reads the catalog once per source and checks every mapped
// column. refresh forces a new catalog read.
func (s *Source) loadLayout(ctx context.Context, refresh bool) (*layout, error) {
	s.mu.Lock()
	cached := s.layout
	s.mu.Unlock()
	if cached != nil && !refresh {
		return cached, nil
	}
	columns, err := s.backend.Columns(ctx, s.settings.schema, s.settings.table)
	if err != nil {
		return nil, err
	}
	built, err := s.buildLayout(columns)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.layout = built
	s.mu.Unlock()
	return built, nil
}

func (s *Source) unknown(reason string) error {
	return fmt.Errorf("%w: table %q: %s (supported: %s)", ErrUnknownLayout, s.Collection(), reason, SupportedLayout)
}

func (s *Source) buildLayout(columns []Column) (*layout, error) {
	if len(columns) == 0 {
		return nil, s.unknown("the table does not exist or has no columns")
	}
	byName := map[string]Column{}
	for _, column := range columns {
		byName[column.Name] = column
	}
	check := func(setting, name string, allowed []string) (Column, error) {
		column, ok := byName[name]
		if !ok {
			return Column{}, s.unknown(fmt.Sprintf("%s %q does not exist", setting, name))
		}
		if !slices.Contains(allowed, column.Type) {
			return Column{}, s.unknown(fmt.Sprintf("%s %q has type %s; supported: %s", setting, name, column.Type, strings.Join(allowed, ", ")))
		}
		return column, nil
	}
	settings := s.settings
	id, err := check("idcolumn", settings.id, idTypes)
	if err != nil {
		return nil, err
	}
	q := Query{
		Schema: settings.schema, Table: settings.table, ID: settings.id, IDType: id.Type,
		Title: settings.title, Author: settings.author, URL: settings.url, Labels: settings.labels,
		Created: settings.created, Updated: settings.updated, MaxTextBytes: memmap.MaxTextBytes,
	}
	optional := []struct {
		setting, name string
		allowed       []string
	}{
		{"titlecolumn", settings.title, textTypes}, {"authorcolumn", settings.author, textTypes},
		{"urlcolumn", settings.url, textTypes}, {"labelscolumn", settings.labels, labelTypes},
		{"createdcolumn", settings.created, timeTypes}, {"updatedcolumn", settings.updated, timeTypes},
	}
	for _, field := range optional {
		if field.name == "" {
			continue
		}
		if _, err := check(field.setting, field.name, field.allowed); err != nil {
			return nil, err
		}
	}
	if s.mapping != nil {
		if _, err := check("payload column", settings.payload, jsonTypes); err != nil {
			return nil, err
		}
		q.Payload, q.TextKey = settings.payload, s.mapping.Text
		for _, key := range s.mapping.Keys() {
			if key != s.mapping.Text {
				q.Keys = append(q.Keys, key)
			}
		}
	} else {
		if _, err := check("textcolumn", settings.text, textTypes); err != nil {
			return nil, err
		}
		q.Text = settings.text
	}
	out := &layout{query: q}
	if settings.vec != "" {
		column, ok := byName[settings.vec]
		if !ok {
			return nil, s.unknown(fmt.Sprintf("vectorcolumn %q does not exist", settings.vec))
		}
		// halfvec, sparsevec and bit columns are read as text but give no
		// usable space; a vector without a dimension has no known space.
		if slices.Contains(vectorTypes, column.Type) && column.TypeMod > 0 && int(column.TypeMod) <= domain.MaxVectorDim {
			out.query.Vector = settings.vec
			out.dim = int(column.TypeMod)
		}
	}
	return out, nil
}

// VectorSpace reports the configured model and metric with the dimension of
// the vector(N) column. It is the zero space without a model, without a
// vector column, for an unsupported vector type or a vector without N.
func (s *Source) VectorSpace(ctx context.Context) (domain.VectorSpace, error) {
	if s.vectors.Model == "" || s.settings.vec == "" {
		return domain.VectorSpace{}, nil
	}
	current, err := s.loadLayout(ctx, true)
	if err != nil {
		return domain.VectorSpace{}, err
	}
	return s.vectors.Space(current.dim, s.metric), nil
}

// Vectors returns the stored vectors of the given item ids with one keyed
// query (WHERE id = ANY($1)). Ids of another provider or table, ids that
// cannot be of the id column's type, rows Read would skip and vectors that
// do not parse to the space are absent.
func (s *Source) Vectors(ctx context.Context, externalIDs []string) ([]domain.ForeignVector, error) {
	if len(externalIDs) > ports.MaxVectorBatch {
		return nil, domain.NewValidationError("pgvector.vectors", fmt.Sprintf("at most %d ids per call", ports.MaxVectorBatch))
	}
	if len(externalIDs) == 0 {
		return nil, nil
	}
	space, err := s.VectorSpace(ctx)
	if err != nil || space.IsZero() {
		return nil, err
	}
	current, err := s.loadLayout(ctx, false)
	if err != nil {
		return nil, err
	}
	wanted := map[string]string{}
	var ids []string
	for _, externalID := range externalIDs {
		foreign, ok := memmap.ForeignID(s.provider, s.Collection(), externalID)
		if !ok || !idFitsType(foreign, current.query.IDType) {
			continue
		}
		if _, seen := wanted[foreign]; !seen {
			wanted[foreign] = externalID
			ids = append(ids, foreign)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	s.count(func(st *Stats) { st.Queries++ })
	rows, err := s.backend.Vectors(ctx, current.query, ids)
	if err != nil {
		return nil, err
	}
	out := make([]domain.ForeignVector, 0, len(rows))
	for _, row := range rows {
		externalID, asked := wanted[row.ID]
		if !asked {
			continue
		}
		values, ok := ParseVectorText(row.Vector, space.Dim)
		if !ok {
			continue
		}
		vector := domain.ForeignVector{ExternalID: externalID, Values: values}
		if vector.Validate(space) == nil {
			delete(wanted, row.ID)
			out = append(out, vector)
		}
	}
	return out, nil
}

// idFitsType reports whether a foreign id can be a value of the id column,
// so the keyed query never fails on a cast.
func idFitsType(id, typeName string) bool {
	switch typeName {
	case "int2":
		_, err := strconv.ParseInt(id, 10, 16)
		return err == nil
	case "int4":
		_, err := strconv.ParseInt(id, 10, 32)
		return err == nil
	case "int8":
		_, err := strconv.ParseInt(id, 10, 64)
		return err == nil
	case "uuid":
		return len(id) == 36 && strings.Count(id, "-") == 4 && strings.ToLower(id) == id
	}
	return true
}

// ParseVectorText parses the pgvector text form "[v1,v2,...]" (the output of
// vector_out) into exactly dim finite float32 values.
func ParseVectorText(text string, dim int) ([]float32, bool) {
	text = strings.TrimSpace(text)
	if dim < 1 || dim > domain.MaxVectorDim || len(text) < 2 || len(text) > dim*32+2 || text[0] != '[' || text[len(text)-1] != ']' {
		return nil, false
	}
	parts := strings.Split(text[1:len(text)-1], ",")
	if len(parts) != dim {
		return nil, false
	}
	out := make([]float32, dim)
	for index, part := range parts {
		value, err := strconv.ParseFloat(strings.TrimSpace(part), 32)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, false
		}
		out[index] = float32(value)
	}
	return out, true
}
