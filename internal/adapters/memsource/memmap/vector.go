package memmap

import (
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// VectorSettings are the vector facts a connection states: the store does
// not know which model produced its vectors, so the connection names it.
type VectorSettings struct {
	// Model is the embedding model; empty means the space is unknown.
	Model string
	// Metric is the configured metric; empty when the setting is absent.
	Metric domain.VectorMetric
	// Normalised reports unit-length vectors (default false).
	Normalised bool
}

// ParseVectorSettings reads "model", "metric" (cosine|dot|l2, optional) and
// "normalised" (true|false, default false). field prefixes errors.
func ParseVectorSettings(settings map[string]string, field string) (VectorSettings, error) {
	out := VectorSettings{Model: strings.TrimSpace(settings["model"])}
	if out.Model != "" {
		probe := domain.VectorSpace{Model: out.Model, Dim: 1, Metric: domain.VectorMetricCosine}
		if err := probe.Validate(); err != nil {
			return VectorSettings{}, domain.NewValidationError(field+".model", "must be one line of at most 200 bytes")
		}
	}
	if raw := strings.ToLower(strings.TrimSpace(settings["metric"])); raw != "" {
		out.Metric = domain.VectorMetric(raw)
		if !out.Metric.Valid() {
			return VectorSettings{}, domain.NewValidationError(field+".metric", "must be cosine, dot or l2")
		}
	}
	normalised, err := Bool(settings, "normalised", field)
	if err != nil {
		return VectorSettings{}, err
	}
	out.Normalised = normalised
	return out, nil
}

// Space builds the space of dim vectors under metric, or the zero space when
// no model is configured or the space is invalid.
func (v VectorSettings) Space(dim int, metric domain.VectorMetric) domain.VectorSpace {
	if v.Model == "" || dim <= 0 || !metric.Valid() {
		return domain.VectorSpace{}
	}
	space := domain.VectorSpace{Model: v.Model, Dim: dim, Metric: metric, Normalised: v.Normalised}
	if space.Validate() != nil {
		return domain.VectorSpace{}
	}
	return space
}

// Bool parses an optional true/false setting; blank is false.
func Bool(settings map[string]string, key, field string) (bool, error) {
	raw := strings.TrimSpace(settings[key])
	if raw == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, domain.NewValidationError(field+"."+key, "must be true or false")
	}
	return value, nil
}
