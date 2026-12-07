package mem0

import (
	"context"
	"fmt"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories delegates to the wrapped store source; a store source that
// cannot count reports domain.ErrUnsupported.
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	counter, ok := s.source.(ports.SourceCounter)
	if !ok {
		return ports.SourceCount{}, fmt.Errorf("%w: mem0 over %s cannot count its store", domain.ErrUnsupported, s.store)
	}
	return counter.CountMemories(ctx)
}

// Fingerprint delegates to the wrapped store source. Only a chroma store is
// a set of files; over qdrant and pgvector it reports domain.ErrUnsupported.
func (s *Source) Fingerprint(ctx context.Context) (string, error) {
	if s.chroma == nil {
		return "", fmt.Errorf("%w: mem0 over %s is a network store and has no file fingerprint", domain.ErrUnsupported, s.store)
	}
	return s.chroma.Fingerprint(ctx)
}

var (
	_ ports.SourceCounter       = (*Source)(nil)
	_ ports.SourceFingerprinter = (*Source)(nil)
)
