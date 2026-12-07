package pgvector

import (
	"context"
	"fmt"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories counts the mapped table with SELECT count(*) in the verified
// read-only session of the backend, with the same identifier validation and
// quoting as Read and without Read's per-pass Since bound. Skipped counts
// the rows Read certainly skips (see Counter); it is a lower bound, since
// Read also trims Unicode spaces that the SQL btrim does not. The table marks
// no deletes.
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	counter, ok := s.backend.(Counter)
	if !ok {
		return ports.SourceCount{}, fmt.Errorf("%w: pgvector: this backend cannot count", domain.ErrUnsupported)
	}
	current, err := s.loadLayout(ctx, false)
	if err != nil {
		return ports.SourceCount{}, err
	}
	query := current.query
	query.Since = ""
	count, err := counter.Count(ctx, query, s.provider+":"+s.Collection()+":")
	if err != nil {
		return ports.SourceCount{}, err
	}
	// Without updatedcolumn every pass reads the whole table again.
	return ports.SourceCount{Live: count.Total, Skipped: count.Skipped, SkipsCounted: true, Rescans: s.mode() != "updated"}, nil
}

var _ ports.SourceCounter = (*Source)(nil)
