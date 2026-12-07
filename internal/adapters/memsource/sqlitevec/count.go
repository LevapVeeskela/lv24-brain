package sqlitevec

import (
	"context"
	"fmt"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories counts the table with its own cursor (by id), independently
// of Read's batches and checkpoints. Live counts every row; Skipped the rows
// Read skips: a NULL or overlong id (counted in SQL), and rows whose id,
// change key or text Read's rules refuse. The table marks no deletes.
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	db, err := s.open(ctx)
	if err != nil {
		return ports.SourceCount{}, err
	}
	defer func() { _ = db.Close() }()
	var bad int
	query := "SELECT COUNT(*) FROM " + memutil.QuoteIdent(s.columns.table) + " WHERE NOT " + s.idOK()
	if err := db.QueryRowContext(ctx, query).Scan(&bad); err != nil {
		return ports.SourceCount{}, fmt.Errorf("sqlite-vec: count rows with bad ids: %w", err)
	}
	// Without an updated column every run reads the whole table again.
	count := ports.SourceCount{Live: bad, Skipped: bad, SkipsCounted: true, Rescans: s.columns.updated == ""}
	position := cursor{}
	for {
		if err := ctx.Err(); err != nil {
			return ports.SourceCount{}, err
		}
		rows, err := s.page(ctx, db, position, false, pageSize)
		if err != nil {
			return ports.SourceCount{}, err
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			count.Live++
			if _, reason := s.classify(r); reason != skipNone {
				count.Skipped++
			}
			position = cursor{Started: true, ID: toValue(r.id)}
		}
	}
	if err := db.Stable(); err != nil {
		return ports.SourceCount{}, err
	}
	return count, nil
}

// Fingerprint hashes the database file (see ports.SourceFingerprinter).
func (s *Source) Fingerprint(ctx context.Context) (string, error) {
	return memutil.FingerprintSQLite(ctx, s.path)
}

var (
	_ ports.SourceCounter       = (*Source)(nil)
	_ ports.SourceFingerprinter = (*Source)(nil)
)
