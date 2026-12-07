package eval

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// HashEmbedderModel names the built-in hashing embedder. It is a regression
// instrument, not a language model: its numbers are never a gate measurement.
const HashEmbedderModel = "hash-v1"

// HashEmbedderDim is the default dimension of hash-v1, the dimension of the
// small multilingual models the gate is about.
const HashEmbedderDim = 384

// hashPrefixRunes is the prefix length added as a second feature of a long
// word, a crude stem so "signed" and "signing" share a feature.
const hashPrefixRunes = 5

// HashEmbedder is a deterministic feature-hashing embedder: every lowercase
// word of a text, and the prefix of a long word, adds a signed unit to one
// dimension chosen by an FNV-1a hash; the sum is normalised to unit length. It
// makes no network call and needs no model, so eval and the latency test run
// anywhere and always give the same vectors.
type HashEmbedder struct {
	dim int
}

// NewHashEmbedder returns hash-v1 with dim dimensions (HashEmbedderDim when
// dim is not positive).
func NewHashEmbedder(dim int) *HashEmbedder {
	if dim <= 0 {
		dim = HashEmbedderDim
	}
	return &HashEmbedder{dim: dim}
}

// Space implements ports.Embedder.
func (h *HashEmbedder) Space(context.Context) (domain.VectorSpace, error) {
	return domain.VectorSpace{Model: HashEmbedderModel, Dim: h.dim, Metric: domain.VectorMetricCosine, Normalised: true}, nil
}

// Embed implements ports.Embedder.
func (h *HashEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 || len(texts) > ports.MaxEmbedBatch {
		return nil, &ports.EmbedderError{Kind: ports.EmbedderBlocked, Message: "batch must hold 1 to 256 texts"}
	}
	out := make([][]float32, 0, len(texts))
	for _, text := range texts {
		if err := ctx.Err(); err != nil {
			return nil, &ports.EmbedderError{Kind: ports.EmbedderUnavailable, Message: "cancelled", Err: err}
		}
		out = append(out, h.vector(text))
	}
	return out, nil
}

// vector hashes the words of text into a unit vector. A text without a word
// maps to the first axis, so no vector is ever zero.
func (h *HashEmbedder) vector(text string) []float32 {
	sums := make([]float64, h.dim)
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		h.add(sums, "w:"+word)
		if runes := []rune(word); len(runes) > hashPrefixRunes {
			h.add(sums, "p:"+string(runes[:hashPrefixRunes]))
		}
	}
	norm := 0.0
	for _, value := range sums {
		norm += value * value
	}
	vector := make([]float32, h.dim)
	if norm == 0 {
		vector[0] = 1
		return vector
	}
	norm = math.Sqrt(norm)
	for index, value := range sums {
		vector[index] = float32(value / norm)
	}
	return vector
}

// add adds the signed unit of one feature.
func (h *HashEmbedder) add(sums []float64, feature string) {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(feature))
	value := hash.Sum64()
	sign := 1.0
	if value>>63 == 1 {
		sign = -1
	}
	sums[value%uint64(h.dim)] += sign
}
