package chroma

import (
	"context"
	"path/filepath"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories walks the selected collections from their start with its own
// cursor, independently of Read's batches and checkpoints, and classifies
// every record with Read's rules. Live counts every record; Skipped those
// Read skips (bad id, oversize or missing document). Chroma marks no deletes.
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	db, err := s.open(ctx)
	if err != nil {
		return ports.SourceCount{}, err
	}
	defer func() { _ = db.Close() }()
	collections, err := s.collections(ctx, db)
	if err != nil {
		return ports.SourceCount{}, err
	}
	if err := s.checkDocuments(ctx, db, collections); err != nil {
		return ports.SourceCount{}, err
	}
	count := ports.SourceCount{SkipsCounted: true}
	for _, c := range collections {
		if err := s.countCollection(ctx, db, c, &count); err != nil {
			return ports.SourceCount{}, err
		}
	}
	if err := db.Stable(); err != nil {
		return ports.SourceCount{}, err
	}
	return count, nil
}

func (s *Source) countCollection(ctx context.Context, db *memutil.DB, c collection, count *ports.SourceCount) error {
	var position cursor
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		records, err := s.page(ctx, db.DB, c, position, pageSize)
		if err != nil || len(records) == 0 {
			return err
		}
		meta, err := s.metadata(ctx, db.DB, records)
		if err != nil {
			return err
		}
		for _, r := range records {
			count.Live++
			if _, reason := s.classify(c, r, meta[r.row]); reason != skipNone {
				count.Skipped++
			}
			position = cursor{Started: true, Seq: r.seq, Row: r.row}
		}
	}
}

// Fingerprint hashes chroma.sqlite3 (see ports.SourceFingerprinter). The
// vector segment folders next to it are not part of the memories and are
// not hashed.
func (s *Source) Fingerprint(ctx context.Context) (string, error) {
	return memutil.FingerprintSQLite(ctx, filepath.Join(s.dir, DatabaseFile))
}

var (
	_ ports.SourceCounter       = (*Source)(nil)
	_ ports.SourceFingerprinter = (*Source)(nil)
)
