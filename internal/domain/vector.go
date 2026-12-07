package domain

import (
	"math"
	"strings"
)

// VectorMetric names how two vectors of one space are compared.
type VectorMetric string

const (
	VectorMetricCosine VectorMetric = "cosine"
	VectorMetricDot    VectorMetric = "dot"
	VectorMetricL2     VectorMetric = "l2"
)

// Valid reports whether m is one of the closed set of metrics.
func (m VectorMetric) Valid() bool {
	switch m {
	case VectorMetricCosine, VectorMetricDot, VectorMetricL2:
		return true
	}
	return false
}

// Limits of a vector space and of one vector (spec S3 §6).
const (
	// MaxVectorDim bounds the dimension of a stored or imported vector.
	MaxVectorDim = 8192
	// MaxVectorModelLength bounds the model name of a space, in bytes.
	MaxVectorModelLength = 200
)

// VectorSpace identifies the space a vector lives in: the embedding model,
// the dimension, the metric and whether vectors are unit length. Two vectors
// may be compared, and a foreign vector may be reused, only when their spaces
// are equal in all four fields (spec S3 §6.3). The zero value means "unknown":
// a source that cannot name its model returns it, and its vectors are then
// never reused.
type VectorSpace struct {
	// Model is the embedding model name exactly as the producer names it.
	Model string `json:"model"`
	// Dim is the number of dimensions, 1 to MaxVectorDim.
	Dim int `json:"dim"`
	// Metric is the comparison the vectors were built for.
	Metric VectorMetric `json:"metric"`
	// Normalised reports unit-length vectors.
	Normalised bool `json:"normalised"`
}

// IsZero reports the unknown space.
func (s VectorSpace) IsZero() bool { return s == VectorSpace{} }

// Equal reports whether both spaces are known and identical. Model names are
// compared byte for byte: a different spelling is a different space.
func (s VectorSpace) Equal(other VectorSpace) bool {
	return !s.IsZero() && s == other
}

// Validate checks a known space. The zero value is not valid; callers test
// IsZero first.
func (s VectorSpace) Validate() error {
	model := strings.TrimSpace(s.Model)
	switch {
	case model == "" || model != s.Model:
		return NewValidationError("vector_space.model", "is required, without leading or trailing space")
	case len(s.Model) > MaxVectorModelLength || !validSingleLine(s.Model):
		return NewValidationError("vector_space.model", "must be one line of at most 200 bytes")
	case s.Dim < 1 || s.Dim > MaxVectorDim:
		return NewValidationError("vector_space.dim", "must be between 1 and 8192")
	case !s.Metric.Valid():
		return NewValidationError("vector_space.metric", "must be cosine, dot or l2")
	}
	return nil
}

// ForeignVector is one vector read from another store, keyed by the external
// id of the item it belongs to (domain.ItemRef.ExternalID of the same
// connection). Its space is the VectorSpace the source reports.
type ForeignVector struct {
	ExternalID string    `json:"externalId"`
	Values     []float32 `json:"values"`
}

// Validate checks the vector against the space it is claimed to live in:
// the id is set, the length equals the dimension and every value is finite.
func (v ForeignVector) Validate(space VectorSpace) error {
	if strings.TrimSpace(v.ExternalID) == "" {
		return NewValidationError("foreign_vector.external_id", "is required")
	}
	if len(v.Values) != space.Dim {
		return NewValidationError("foreign_vector.values", "length must equal the dimension of the space")
	}
	for _, value := range v.Values {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return NewValidationError("foreign_vector.values", "must be finite numbers")
		}
	}
	return nil
}

// validSingleLine reports text without control characters or line breaks.
func validSingleLine(text string) bool {
	for _, r := range text {
		if r < 0x20 || r == 0x7f || r == ' ' || r == ' ' {
			return false
		}
	}
	return true
}
