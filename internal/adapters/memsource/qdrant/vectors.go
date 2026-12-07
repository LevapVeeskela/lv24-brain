package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memmap"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// vectorParams is the documented shape of one dense vector configuration.
type vectorParams struct {
	Size        *int            `json:"size"`
	Distance    *string         `json:"distance"`
	Multivector json.RawMessage `json:"multivector_config"`
}

// VectorSpace reads the collection configuration and reports the configured
// model with the size and distance of the dense vector. It is the zero space
// without a model, for Manhattan distance, multi-vectors, a collection
// without a dense vector or a vectorname that does not match the
// configuration (unnamed vs named).
func (s *Source) VectorSpace(ctx context.Context) (domain.VectorSpace, error) {
	if s.vectors.Model == "" {
		return domain.VectorSpace{}, nil
	}
	raw, err := s.collectionInfo(ctx)
	if err != nil {
		return domain.VectorSpace{}, err
	}
	params, ok := s.selectParams(raw)
	if !ok {
		return domain.VectorSpace{}, nil
	}
	metric, ok := metricOf(*params.Distance)
	if !ok {
		return domain.VectorSpace{}, nil
	}
	return s.vectors.Space(*params.Size, metric), nil
}

// selectParams picks the dense vector configuration the source reads.
func (s *Source) selectParams(raw json.RawMessage) (vectorParams, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return vectorParams{}, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return vectorParams{}, false
	}
	selected := raw
	if _, unnamed := fields["size"]; unnamed {
		if s.vectorName != "" {
			return vectorParams{}, false
		}
	} else {
		named, ok := fields[s.vectorName]
		if s.vectorName == "" || !ok {
			return vectorParams{}, false
		}
		selected = named
	}
	var params vectorParams
	if json.Unmarshal(selected, &params) != nil || params.Size == nil || params.Distance == nil {
		return vectorParams{}, false
	}
	multi := bytes.TrimSpace(params.Multivector)
	if len(multi) > 0 && !bytes.Equal(multi, []byte("null")) {
		return vectorParams{}, false
	}
	return params, true
}

func metricOf(distance string) (domain.VectorMetric, bool) {
	switch distance {
	case "Cosine":
		return domain.VectorMetricCosine, true
	case "Dot":
		return domain.VectorMetricDot, true
	case "Euclid":
		return domain.VectorMetricL2, true
	}
	return "", false
}

// Vectors returns the stored vectors of the given item ids. Ids of another
// provider or collection, ids that are not point ids (or idkey values) and
// points Read would skip are absent. Point ids are retrieved in chunks of 64
// with POST /collections/{c}/points; with idkey the points are found by a
// scroll filtered with "match any" on that key.
func (s *Source) Vectors(ctx context.Context, externalIDs []string) ([]domain.ForeignVector, error) {
	if len(externalIDs) > ports.MaxVectorBatch {
		return nil, domain.NewValidationError("qdrant.vectors", fmt.Sprintf("at most %d ids per call", ports.MaxVectorBatch))
	}
	if len(externalIDs) == 0 {
		return nil, nil
	}
	space, err := s.VectorSpace(ctx)
	if err != nil || space.IsZero() {
		return nil, err
	}
	wanted := map[string]struct{}{}
	var foreign []string
	for _, id := range externalIDs {
		value, ok := memmap.ForeignID(s.provider, s.collection, id)
		if !ok {
			continue
		}
		if _, seen := wanted[id]; !seen {
			wanted[id] = struct{}{}
			foreign = append(foreign, value)
		}
	}
	var points []point
	if s.mapping.ID != "" {
		points, err = s.findByKey(ctx, foreign)
	} else {
		points, err = s.retrieve(ctx, foreign)
	}
	if err != nil {
		return nil, err
	}
	out := make([]domain.ForeignVector, 0, len(points))
	for _, p := range points {
		if _, outcome := s.mapping.Map(p.Payload); outcome != memmap.OutcomeItem {
			continue
		}
		id, ok := s.externalID(p)
		if _, asked := wanted[id]; !ok || !asked {
			continue
		}
		values, ok := s.denseVector(p.Vector, space.Dim)
		if !ok {
			continue
		}
		vector := domain.ForeignVector{ExternalID: id, Values: values}
		if vector.Validate(space) == nil {
			delete(wanted, id)
			out = append(out, vector)
		}
	}
	return out, nil
}

func (s *Source) withVector() any {
	if s.vectorName != "" {
		return []string{s.vectorName}
	}
	return true
}

// retrieve reads points by id in chunks.
func (s *Source) retrieve(ctx context.Context, foreign []string) ([]point, error) {
	var ids []any
	for _, value := range foreign {
		if id, ok := pointIDValue(value); ok {
			ids = append(ids, id)
		}
	}
	var out []point
	for start := 0; start < len(ids); start += vectorChunk {
		points, err := halving(ids[start:min(start+vectorChunk, len(ids))], func(chunk []any) ([]point, error) {
			var answer struct {
				Result *[]point `json:"result"`
			}
			body := map[string]any{"ids": chunk, "with_payload": s.mapping.Keys(), "with_vector": s.withVector()}
			if err := s.post(ctx, s.collectionPath("/points"), body, &answer); err != nil {
				return nil, err
			}
			if answer.Result == nil {
				return nil, s.unknown("the retrieve answer has no result list")
			}
			return *answer.Result, nil
		})
		if err != nil {
			return nil, err
		}
		out = append(out, points...)
	}
	return out, nil
}

// halving runs fetch over ids; when the answer is over the response cap it
// splits ids in two and tries each half, down to one id, whose oversized
// answer is dropped (that id gets no vector).
func halving[T any](ids []T, fetch func([]T) ([]point, error)) ([]point, error) {
	points, err := fetch(ids)
	if !errors.Is(err, errTooLarge) {
		return points, err
	}
	if len(ids) == 1 {
		return nil, nil
	}
	middle := len(ids) / 2
	first, err := halving(ids[:middle], fetch)
	if err != nil {
		return nil, err
	}
	second, err := halving(ids[middle:], fetch)
	if err != nil {
		return nil, err
	}
	return append(first, second...), nil
}

// keyFilter matches the idkey value against the asked ids. Qdrant matches
// typed values, so a numeric payload id (read as "42") is matched with an
// integer list and a string id with a string list.
func (s *Source) keyFilter(chunk []string) map[string]any {
	should := []any{map[string]any{"key": s.mapping.ID, "match": map[string]any{"any": chunk}}}
	var integers []int64
	for _, value := range chunk {
		if number, err := strconv.ParseInt(value, 10, 64); err == nil && strconv.FormatInt(number, 10) == value {
			integers = append(integers, number)
		}
	}
	if len(integers) > 0 {
		should = append(should, map[string]any{"key": s.mapping.ID, "match": map[string]any{"any": integers}})
	}
	return map[string]any{"should": should}
}

// findByKey scrolls the points whose idkey value is one of foreign.
func (s *Source) findByKey(ctx context.Context, foreign []string) ([]point, error) {
	var out []point
	for start := 0; start < len(foreign); start += vectorChunk {
		points, err := halving(foreign[start:min(start+vectorChunk, len(foreign))], func(chunk []string) ([]point, error) {
			return s.scrollByKey(ctx, chunk)
		})
		if err != nil {
			return nil, err
		}
		out = append(out, points...)
	}
	return out, nil
}

func (s *Source) scrollByKey(ctx context.Context, chunk []string) ([]point, error) {
	var out []point
	var offset json.RawMessage
	// A key may repeat; stop after a bounded number of pages.
	for pages := 0; pages < 4; pages++ {
		body := map[string]any{"limit": len(chunk), "filter": s.keyFilter(chunk), "with_payload": s.mapping.Keys(), "with_vector": s.withVector()}
		if len(offset) > 0 {
			body["offset"] = offset
		}
		var answer scrollAnswer
		if err := s.post(ctx, s.collectionPath("/points/scroll"), body, &answer); err != nil {
			return nil, err
		}
		if answer.Result == nil || answer.Result.Points == nil {
			return nil, s.unknown("the scroll answer has no result.points")
		}
		out = append(out, *answer.Result.Points...)
		next := bytes.TrimSpace(answer.Result.NextPageOffset)
		if len(next) == 0 || bytes.Equal(next, []byte("null")) {
			break
		}
		offset = json.RawMessage(bytes.Clone(next))
	}
	return out, nil
}

// denseVector reads the point's vector (the named one when vectorname is
// set) as dim finite float32 values.
func (s *Source) denseVector(raw json.RawMessage, dim int) ([]float32, bool) {
	raw = bytes.TrimSpace(raw)
	if s.vectorName != "" {
		var named map[string]json.RawMessage
		if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &named) != nil {
			return nil, false
		}
		raw = bytes.TrimSpace(named[s.vectorName])
	}
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var values []float64
	if json.Unmarshal(raw, &values) != nil || len(values) != dim {
		return nil, false
	}
	out := make([]float32, len(values))
	for index, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) > math.MaxFloat32 {
			return nil, false
		}
		out[index] = float32(value)
	}
	return out, true
}
