package app

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Foreign vector reads (spec S3 §6.3). This file is the only host code that
// calls ports.VectorSource (TestOnlyVectorIntakeCallsVectorSource): the
// sidecar intake of IndexVectors, the vector dedup signal of the memory
// digest and `brain unify report` share these helpers, and each caller runs
// them only while embeddings are enabled. No record or item text is sent
// anywhere here; only stored vectors are read.

// SourceSpaceReading is the space a source reported and its comparison with
// the active space (SourceSpaceEqual, ...), read once and shared by callers
// that would otherwise ask the source twice.
type SourceSpaceReading struct {
	Space  domain.VectorSpace
	Status string
}

// readSourceSpace asks source for its space and compares it with the active
// space. accepted is true for an equal space, or one that differs only by
// normalised false under cosine (its vectors are normalised on intake).
func readSourceSpace(ctx context.Context, source ports.VectorSource, active domain.VectorSpace) (domain.VectorSpace, string, bool) {
	space, err := source.VectorSpace(ctx)
	if err != nil {
		return domain.VectorSpace{}, SourceSpaceError, false
	}
	status, accepted := classifySourceSpace(space, active)
	return space, status, accepted
}

// classifySourceSpace is the comparison of readSourceSpace for a space that
// was read without error.
func classifySourceSpace(space, active domain.VectorSpace) (string, bool) {
	switch {
	case space.IsZero() || space.Validate() != nil:
		return SourceSpaceUnknown, false
	case space.Equal(active):
		return SourceSpaceEqual, true
	case space.Metric == domain.VectorMetricCosine && !space.Normalised && withNormalised(space).Equal(active):
		return SourceSpaceNormalised, true
	default:
		return SourceSpaceDifferent, false
	}
}

func withNormalised(space domain.VectorSpace) domain.VectorSpace {
	space.Normalised = true
	return space
}

// readForeignVectors reads the vectors of ids (at most ports.MaxVectorBatch)
// from source and returns the valid ones in sourceSpace as unit vectors, by
// external id. An id the source does not answer is absent.
func readForeignVectors(ctx context.Context, source ports.VectorSource, sourceSpace domain.VectorSpace, ids []string) (map[string][]float32, error) {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	vectors, err := source.Vectors(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]float32, len(vectors))
	for _, vector := range vectors {
		if !wanted[vector.ExternalID] || vector.Validate(sourceSpace) != nil {
			continue
		}
		if unit, ok := unitVector(vector.Values); ok {
			out[vector.ExternalID] = unit
		}
	}
	return out, nil
}
