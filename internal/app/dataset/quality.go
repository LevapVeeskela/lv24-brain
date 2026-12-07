package dataset

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"math/bits"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Quality rules (spec S6 §5, §6, §7). Every rejected example is counted under
// one rule in the manifest.
const (
	// RuleTooShort: a required field has fewer than MinFieldRunes runes
	// after trimming (an empty field included).
	RuleTooShort = "too_short"
	// RuleTooLong: a field has more than MaxFieldRunes runes, the example
	// more than MaxExampleRunes in all, or a conversation more than
	// MaxMessages turns.
	RuleTooLong = "too_long"
	// RuleDuplicate: the scrubbed content hash equals a kept example's.
	RuleDuplicate = "duplicate"
	// RuleNearDuplicate: the simhash is within NearDuplicateDistance bits of
	// a kept example's; the higher-weight one is kept.
	RuleNearDuplicate = "near_duplicate"
	// RuleScrubRefused: strict mode found a credential (spec S6 §6).
	RuleScrubRefused = "scrub_refused"
	// RulePairOnlySource: a record the default filters admit only as the
	// rejected side of a pair was used otherwise (spec S6 §7).
	RulePairOnlySource = "pair_only_source"
	// RuleSameTextScrubbed: a preference example whose chosen and rejected
	// answers are equal after scrubbing.
	RuleSameTextScrubbed = "same_text_scrubbed"
)

// Rules returns every rule name in report order.
func Rules() []string {
	return []string{RulePairOnlySource, RuleScrubRefused, RuleTooShort, RuleTooLong, RuleSameTextScrubbed, RuleDuplicate, RuleNearDuplicate}
}

// Default quality thresholds. The spec names the rules, not the numbers.
const (
	DefaultMinFieldRunes         = 3
	DefaultMaxFieldRunes         = 32768
	DefaultNearDuplicateDistance = 3
	DefaultMaxExampleRunes       = 262144
	DefaultMaxMessages           = 1024
	// NearDuplicateMinWords: texts with fewer words are compared by exact
	// hash only, because a simhash of a few words is unstable.
	NearDuplicateMinWords = 6
)

// Quality holds the thresholds of a build. Zero values take the defaults; a
// negative NearDuplicateDistance turns near-duplicate detection off.
type Quality struct {
	MinFieldRunes         int `json:"minFieldRunes"`
	MaxFieldRunes         int `json:"maxFieldRunes"`
	NearDuplicateDistance int `json:"nearDuplicateDistance"`
	MaxExampleRunes       int `json:"maxExampleRunes"`
	MaxMessages           int `json:"maxMessages"`
}

func (q Quality) withDefaults() Quality {
	if q.MinFieldRunes == 0 {
		q.MinFieldRunes = DefaultMinFieldRunes
	}
	if q.MaxFieldRunes == 0 {
		q.MaxFieldRunes = DefaultMaxFieldRunes
	}
	if q.NearDuplicateDistance == 0 {
		q.NearDuplicateDistance = DefaultNearDuplicateDistance
	}
	if q.MaxExampleRunes == 0 {
		q.MaxExampleRunes = DefaultMaxExampleRunes
	}
	if q.MaxMessages == 0 {
		q.MaxMessages = DefaultMaxMessages
	}
	return q
}

func (q Quality) validate() error {
	if q.MinFieldRunes < 0 || q.MaxFieldRunes < q.MinFieldRunes {
		return domain.NewValidationError("dataset.quality", "field length bounds must satisfy 0 <= min <= max")
	}
	if q.MaxExampleRunes < q.MaxFieldRunes || q.MaxMessages < 2 {
		return domain.NewValidationError("dataset.quality", "maxExampleRunes must be at least maxFieldRunes and maxMessages at least 2")
	}
	if q.NearDuplicateDistance > 32 {
		return domain.NewValidationError("dataset.quality.nearDuplicateDistance", "must be at most 32 bits")
	}
	return nil
}

// field is one text of an example.
type field struct {
	name     string
	value    string
	required bool
}

// contentFields lists the texts of an example in a fixed order.
func contentFields(e domain.DatasetExample, shape domain.DatasetShape) []field {
	switch shape {
	case domain.DatasetShapeInstruction:
		return []field{{"system", e.System, false}, {"instruction", e.Instruction, true},
			{"input", e.Input, false}, {"output", e.Output, true}}
	case domain.DatasetShapeConversation:
		out := make([]field, len(e.Messages))
		for i, m := range e.Messages {
			out[i] = field{"messages." + m.Role, m.Content, true}
		}
		return out
	case domain.DatasetShapePreference:
		return []field{{"prompt", e.Prompt, true}, {"chosen", e.Chosen, true}, {"rejected", e.Rejected, true}}
	case domain.DatasetShapeTriplet:
		out := []field{{"query", e.Query, true}, {"positive", e.Positive, true}}
		for _, n := range e.Negatives {
			out = append(out, field{"negatives", n, true})
		}
		return out
	default:
		return nil
	}
}

// checkShape reports fields set outside the example's shape and malformed
// conversations: both are recipe bugs.
func checkShape(e domain.DatasetExample, shape domain.DatasetShape) string {
	instruction := e.System != "" || e.Instruction != "" || e.Input != "" || e.Output != ""
	conversation := len(e.Messages) > 0
	preference := e.Prompt != "" || e.Chosen != "" || e.Rejected != ""
	triplet := e.Query != "" || e.Positive != "" || len(e.Negatives) > 0
	set := []struct {
		shape domain.DatasetShape
		on    bool
	}{
		{domain.DatasetShapeInstruction, instruction},
		{domain.DatasetShapeConversation, conversation},
		{domain.DatasetShapePreference, preference},
		{domain.DatasetShapeTriplet, triplet},
	}
	for _, other := range set {
		if other.shape != shape && other.on {
			return fmt.Sprintf("a %s example sets %s fields", shape, other.shape)
		}
	}
	if reason := checkMetaKeys(e.Meta); reason != "" {
		return reason
	}
	if shape == domain.DatasetShapeConversation {
		return checkConversation(e.Messages)
	}
	return ""
}

// metaKeyPattern is the shape of a recipe meta key. Keys are written as they
// are (only values are scrubbed), so they must be short static identifiers.
var metaKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ReservedMetaKeys are set by the build; a recipe may not use them.
func ReservedMetaKeys() []string { return []string{"id", "group", "recipe", "language", "tokens"} }

// checkMetaKeys refuses malformed and reserved keys. The message never
// repeats the key: a malformed key may be personal data.
func checkMetaKeys(meta map[string]string) string {
	for key := range meta {
		if !metaKeyPattern.MatchString(key) {
			return "a meta key is not a lowercase identifier of at most 32 characters"
		}
		if slices.Contains(ReservedMetaKeys(), key) {
			return "a meta key is reserved for the build (id, group, recipe, language, tokens)"
		}
	}
	return ""
}

func checkConversation(messages []domain.DatasetMessage) string {
	var user, assistant bool
	for i, m := range messages {
		switch m.Role {
		case domain.DatasetRoleSystem:
			if i != 0 {
				return "a system turn may only come first"
			}
		case domain.DatasetRoleUser:
			user = true
		case domain.DatasetRoleAssistant:
			assistant = true
		default:
			return fmt.Sprintf("unknown chat role %q", m.Role)
		}
	}
	if !user || !assistant {
		return "a conversation needs a user and an assistant turn"
	}
	return ""
}

// lengthRule returns the first length rule an example breaks and the field
// ("example" for the total, "messages" for the turn count).
func lengthRule(fields []field, shape domain.DatasetShape, q Quality) (string, string) {
	if shape == domain.DatasetShapeConversation && len(fields) > q.MaxMessages {
		return RuleTooLong, "messages"
	}
	total := 0
	for _, f := range fields {
		n := utf8.RuneCountInString(f.value)
		total += n
		if f.required && utf8.RuneCountInString(strings.TrimSpace(f.value)) < q.MinFieldRunes {
			return RuleTooShort, f.name
		}
		if n > q.MaxFieldRunes {
			return RuleTooLong, f.name
		}
	}
	if total > q.MaxExampleRunes {
		return RuleTooLong, "example"
	}
	return "", ""
}

// contentText joins the texts of an example for hashing and measuring.
func contentText(fields []field) string {
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(0)
		}
		b.WriteString(f.name)
		b.WriteByte('=')
		b.WriteString(f.value)
	}
	return b.String()
}

// valueText joins the values only, for the simhash and the language tag, so
// field names neither count as words nor pull examples together.
func valueText(fields []field) string {
	values := make([]string, len(fields))
	for i, f := range fields {
		values[i] = f.value
	}
	return strings.Join(values, " ")
}

func contentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// words splits text into lowercase runs of letters and digits.
func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// simhash is a 64-bit Charikar simhash over word unigrams and bigrams
// (FNV-1a feature hashes, equal weights). ok is false for texts with fewer
// than NearDuplicateMinWords words.
func simhash(text string) (uint64, bool) {
	ws := words(text)
	if len(ws) < NearDuplicateMinWords {
		return 0, false
	}
	var acc [64]int
	add := func(feature string) {
		h := fnv.New64a()
		h.Write([]byte(feature))
		v := h.Sum64()
		for bit := 0; bit < 64; bit++ {
			if v&(1<<uint(bit)) != 0 {
				acc[bit]++
			} else {
				acc[bit]--
			}
		}
	}
	for i, w := range ws {
		add(w)
		if i > 0 {
			add(ws[i-1] + " " + w)
		}
	}
	var out uint64
	for bit := 0; bit < 64; bit++ {
		if acc[bit] > 0 {
			out |= 1 << uint(bit)
		}
	}
	return out, true
}

func hamming(a, b uint64) int { return bits.OnesCount64(a ^ b) }

// Language tags of spec S6 §5.
const (
	LanguageEN    = "en"
	LanguageRU    = "ru"
	LanguageOther = "other"
)

// languageOf tags a text by its letters: Cyrillic letters make "ru", Latin
// letters "en", anything else (or no letters) "other". It is a script test,
// not a language model: French text is tagged "en".
func languageOf(text string) string {
	var latin, cyrillic, other int
	for _, r := range text {
		switch {
		case !unicode.IsLetter(r):
		case unicode.Is(unicode.Cyrillic, r):
			cyrillic++
		case unicode.Is(unicode.Latin, r):
			latin++
		default:
			other++
		}
	}
	switch {
	case cyrillic > 0 && cyrillic >= latin && cyrillic >= other:
		return LanguageRU
	case latin > 0 && latin >= other:
		return LanguageEN
	default:
		return LanguageOther
	}
}

// approxTokens estimates a token count: one token per four ASCII bytes and
// one per three other runes, rounded up. It is an estimate for budgeting, not
// any tokenizer's count.
func approxTokens(text string) int {
	var ascii, wide int
	for _, r := range text {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			wide++
		}
	}
	return (ascii+3)/4 + (wide+2)/3
}

// nearIndex finds kept simhashes within a distance. It splits the 64 bits
// into bands so that, by the pigeonhole principle, any two hashes within
// distance d < bands share one band exactly; only those are compared.
type nearIndex struct {
	distance int
	bands    int
	width    uint
	buckets  []map[uint64][]nearEntry
}

type nearEntry struct {
	hash uint64
	id   string
}

func newNearIndex(distance int) *nearIndex {
	bands := distance + 1
	if bands < 4 {
		bands = 4
	}
	for 64%bands != 0 {
		bands++
	}
	idx := &nearIndex{distance: distance, bands: bands, width: uint(64 / bands)}
	idx.buckets = make([]map[uint64][]nearEntry, bands)
	for i := range idx.buckets {
		idx.buckets[i] = map[uint64][]nearEntry{}
	}
	return idx
}

func (x *nearIndex) band(hash uint64, i int) uint64 {
	mask := uint64(1)<<x.width - 1
	return (hash >> (uint(i) * x.width)) & mask
}

// find returns the id of a kept hash within the distance, or "". Among
// several matches it returns the smallest id, so the result does not depend
// on map order.
func (x *nearIndex) find(hash uint64) string {
	best := ""
	for i := 0; i < x.bands; i++ {
		for _, e := range x.buckets[i][x.band(hash, i)] {
			if hamming(e.hash, hash) <= x.distance && (best == "" || e.id < best) {
				best = e.id
			}
		}
	}
	return best
}

func (x *nearIndex) add(hash uint64, id string) {
	for i := 0; i < x.bands; i++ {
		key := x.band(hash, i)
		x.buckets[i][key] = append(x.buckets[i][key], nearEntry{hash: hash, id: id})
	}
}
