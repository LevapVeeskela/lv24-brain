package engram

import (
	"context"
	"path/filepath"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories pages every observation from the start with its own cursor,
// independently of Read's batches and checkpoints, and classifies each with
// Read's rules. Rows that share an id end in the state of the last one in
// read order: Live counts the ids whose last row is a memory, Deleted those
// whose last row has deleted_at set. Rows Read skips (bad id, overlong
// change key or content, empty text) are added to Live and Skipped.
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	pager, closePager, err := s.openPager(ctx)
	if err != nil {
		return ports.SourceCount{}, err
	}
	defer closePager()
	state := map[string]bool{}
	skipped := 0
	keyed := true
	var position cursor
	for {
		if err := ctx.Err(); err != nil {
			return ports.SourceCount{}, err
		}
		rows, hasMarker, err := pager.page(ctx, pageOf(position, false, pageSize))
		if err != nil {
			return ports.SourceCount{}, s.layoutError(err)
		}
		keyed = hasMarker
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			position.Key, position.ID = row.ChangeKey, row.RowID
			externalID, deleted, reason := classify(row)
			if reason != skipNone {
				skipped++
				continue
			}
			state[externalID] = !deleted
		}
	}
	if err := pager.stable(); err != nil {
		return ports.SourceCount{}, err
	}
	// Without a change marker every run reads the whole store again.
	count := ports.SourceCount{Live: skipped, Skipped: skipped, SkipsCounted: true, Rescans: !keyed}
	for _, live := range state {
		if live {
			count.Live++
		} else {
			count.Deleted++
		}
	}
	return count, nil
}

// Fingerprint hashes the store file under its base name; a SQLite store
// with side files is refused (see ports.SourceFingerprinter).
func (s *Source) Fingerprint(ctx context.Context) (string, error) {
	isDB, err := memutil.IsSQLite(s.path)
	if err != nil {
		return "", err
	}
	if isDB {
		return memutil.FingerprintSQLite(ctx, s.path)
	}
	return memutil.HashFiles(ctx, []memutil.StoreFile{{Name: filepath.Base(s.path), Path: s.path}})
}

var (
	_ ports.SourceCounter       = (*Source)(nil)
	_ ports.SourceFingerprinter = (*Source)(nil)
)
