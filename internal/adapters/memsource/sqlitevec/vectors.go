package sqlitevec

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// VectorSpace reports the configured model with the one dimension found in
// the vector column; see the package doc.
func (s *Source) VectorSpace(ctx context.Context) (domain.VectorSpace, error) {
	if s.space.IsZero() {
		return domain.VectorSpace{}, ctx.Err()
	}
	db, err := s.open(ctx)
	if err != nil {
		return domain.VectorSpace{}, err
	}
	defer func() { _ = db.Close() }()
	return s.vectorSpace(ctx, db)
}

// vectorSpace returns the cached space while the file is unchanged, else
// scans the distinct dimensions of the vector column.
func (s *Source) vectorSpace(ctx context.Context, db *memutil.DB) (domain.VectorSpace, error) {
	info, err := os.Stat(s.path)
	if err != nil {
		return domain.VectorSpace{}, fmt.Errorf("sqlite-vec: stat database: %w", err)
	}
	s.mu.Lock()
	cached := s.dim
	s.mu.Unlock()
	if cached.valid && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		return cached.space, nil
	}
	vector := memutil.QuoteIdent(s.columns.vector)
	query := fmt.Sprintf(`SELECT DISTINCT CASE typeof(%[1]s)
		WHEN 'blob' THEN CASE WHEN length(%[1]s) %% 4 = 0 THEN length(%[1]s) / 4 ELSE -1 END
		WHEN 'text' THEN length(%[1]s) - length(replace(%[1]s, ',', '')) + 1
		ELSE -1 END FROM %[2]s WHERE %[1]s IS NOT NULL LIMIT 2`, vector, memutil.QuoteIdent(s.columns.table))
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return domain.VectorSpace{}, fmt.Errorf("sqlite-vec: read vector dimensions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var dims []int
	for rows.Next() {
		var dim int
		if err := rows.Scan(&dim); err != nil {
			return domain.VectorSpace{}, fmt.Errorf("sqlite-vec: read vector dimensions: %w", err)
		}
		dims = append(dims, dim)
	}
	if err := rows.Err(); err != nil {
		return domain.VectorSpace{}, fmt.Errorf("sqlite-vec: read vector dimensions: %w", err)
	}
	space := domain.VectorSpace{}
	if len(dims) == 1 && dims[0] >= 1 && dims[0] <= domain.MaxVectorDim {
		space = s.space
		space.Dim = dims[0]
	}
	if err := db.Stable(); err != nil {
		return domain.VectorSpace{}, err
	}
	s.mu.Lock()
	s.dim = dimCache{size: info.Size(), modTime: info.ModTime(), space: space, valid: true}
	s.mu.Unlock()
	return space, nil
}

// Vectors returns the stored vectors of the asked items, looked up by id.
// A row that Read skips (bad id, no text) has no vector.
func (s *Source) Vectors(ctx context.Context, externalIDs []string) ([]domain.ForeignVector, error) {
	if len(externalIDs) > ports.MaxVectorBatch {
		return nil, domain.NewValidationError("sqlite-vec.vectors", fmt.Sprintf("at most %d ids per call", ports.MaxVectorBatch))
	}
	if s.space.IsZero() || len(externalIDs) == 0 {
		return nil, ctx.Err()
	}
	prefix := Name + ":" + s.columns.table + ":"
	asked := map[string]bool{}
	var args []any
	for _, id := range externalIDs {
		if foreign, ok := strings.CutPrefix(id, prefix); ok && !asked[id] {
			asked[id] = true
			args = append(args, foreign)
			// A column without type affinity compares an integer with a
			// text value as different, so a canonical integer id is also
			// bound as an integer.
			if number, err := strconv.ParseInt(foreign, 10, 64); err == nil && strconv.FormatInt(number, 10) == foreign {
				args = append(args, number)
			}
		}
	}
	if len(args) == 0 {
		return nil, ctx.Err()
	}
	db, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	space, err := s.vectorSpace(ctx, db)
	if err != nil || space.IsZero() {
		return nil, err
	}
	query := "SELECT " + s.selectList(true) + " FROM " + memutil.QuoteIdent(s.columns.table) +
		" WHERE " + s.idExpr() + " IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") + ")"
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite-vec: read vectors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.ForeignVector
	for rows.Next() {
		r, err := scanRow(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("sqlite-vec: read vector row: %w", err)
		}
		externalID, ok := s.externalID(r.id)
		if !ok || r.keyTooLong || !asked[externalID] || r.text == nil || !memutil.ValidText(*r.text) {
			continue
		}
		vector := domain.ForeignVector{ExternalID: externalID, Values: decodeVector(r.vector)}
		if vector.Validate(space) == nil {
			out = append(out, vector)
			delete(asked, externalID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite-vec: read vectors: %w", err)
	}
	return out, db.Stable()
}

// decodeVector reads a little-endian float32 BLOB or a JSON number array;
// anything else is nil.
func decodeVector(raw any) []float32 {
	switch v := raw.(type) {
	case []byte:
		if len(v) == 0 || len(v)%4 != 0 {
			return nil
		}
		values := make([]float32, len(v)/4)
		for index := range values {
			values[index] = math.Float32frombits(binary.LittleEndian.Uint32(v[index*4:]))
		}
		return values
	case string:
		var values []float32
		if json.Unmarshal([]byte(v), &values) != nil {
			return nil
		}
		return values
	}
	return nil
}

var _ ports.VectorSource = (*Source)(nil)
