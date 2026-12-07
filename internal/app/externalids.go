package app

import (
	"context"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// externalOrigins projects a record source into the identity map rows of its
// index document: every origin, the primary one first. A record without a
// source or without external ids has none.
func externalOrigins(source *domain.SourceRef) []domain.ExternalOrigin {
	if source == nil {
		return nil
	}
	return source.Origins()
}

// Source returns the provenance source of the record, nil when it has none.
func (r Record) Source() *domain.SourceRef {
	switch {
	case r.Note != nil:
		return r.Note.Source
	case r.Decision != nil:
		return r.Decision.Source
	case r.Attempt != nil:
		return r.Attempt.Source
	case r.Handoff != nil:
		return r.Handoff.Source
	default:
		return nil
	}
}

// Origins returns every external origin of the record, the primary one first.
func (r Record) Origins() []domain.ExternalOrigin {
	return externalOrigins(r.Source())
}

// FindByExternalID looks up the records known under an external origin in the
// identity map of the search index. An empty system matches every system. An
// index without an identity map (none configured, or a server-side index)
// returns an empty result, like the relation listing.
//
// The system (when set) and the id are validated first, so an invalid input
// is a validation error whether or not the index has an identity map.
func (a *App) FindByExternalID(ctx context.Context, system, externalID string) ([]ports.ExternalIDMatch, error) {
	system = strings.TrimSpace(system)
	if system != "" {
		if err := domain.ValidateOriginSystem("system", system); err != nil {
			return nil, err
		}
	}
	if err := domain.ValidateExternalID("externalId", externalID); err != nil {
		return nil, err
	}
	index, ok := a.deps.Index.(ports.ExternalIDIndex)
	if !ok {
		return []ports.ExternalIDMatch{}, nil
	}
	return index.FindByExternalID(ctx, system, externalID)
}
