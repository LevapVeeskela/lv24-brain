package qdrant

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories asks POST /collections/{collection}/points/count with
// {"exact": true} and no filter, the same points the scroll of Read visits.
// The API reference (api.qdrant.tech, "Count points", checked 2026-12-07)
// answers {"result": {"count": N}}; "exact" is sent explicitly because the
// documentation page describes the default as approximate. Qdrant tells
// nothing about the texts, so SkipsCounted is false: the points Read skips
// (no text, bad id, duplicate idkey, too large) are not known. Qdrant marks
// no deletes. Every pass scrolls the whole collection again (Rescans).
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	var answer struct {
		Result *struct {
			Count *int `json:"count"`
		} `json:"result"`
	}
	if err := s.post(ctx, s.collectionPath("/points/count"), map[string]any{"exact": true}, &answer); err != nil {
		return ports.SourceCount{}, err
	}
	if answer.Result == nil || answer.Result.Count == nil || *answer.Result.Count < 0 {
		return ports.SourceCount{}, s.unknown("the count answer has no result.count")
	}
	return ports.SourceCount{Live: *answer.Result.Count, Rescans: true}, nil
}

var _ ports.SourceCounter = (*Source)(nil)
