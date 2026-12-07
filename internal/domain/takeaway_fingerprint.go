package domain

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	// TakeawayFingerprintPrefix names the sketch algorithm in a stored
	// fingerprint, so a later algorithm can live next to it.
	TakeawayFingerprintPrefix = "simhash:"
	// TakeawayReinforceDistance is the largest Hamming distance between two
	// takeaway fingerprints at which a new takeaway reinforces an existing one
	// of the same project and polarity (spec S2 §5). It is the documented
	// near-duplicate threshold of the record dedup.
	TakeawayReinforceDistance = NearDuplicateHammingDistance

	takeawayFingerprintHexLength = 16
)

// TakeawayFingerprintText is the text a takeaway fingerprint is computed
// over: the trigger and the recommendation, joined and passed through
// NormalizeDedupText. Normalisation lower-cases, folds ё to е, treats every
// rune that is not a letter or a digit (punctuation, Markdown markup, quotes,
// dashes) as a separator and collapses whitespace. Word order still matters
// for the joined text but not for the sketch: Simhash64 weighs words equally.
// Digits are kept as written; "3" and "three" stay different words.
func TakeawayFingerprintText(trigger, recommendation string) string {
	return NormalizeDedupText(trigger + "\n" + recommendation)
}

// TakeawayFingerprint returns "simhash:<16 lowercase hex>", the 64-bit
// Simhash64 sketch of TakeawayFingerprintText. It is pure and deterministic
// across machines and processes. A text that normalises to nothing has no
// fingerprint: the result is "" (which Validate refuses), never the sketch of
// an empty text.
func TakeawayFingerprint(trigger, recommendation string) string {
	text := TakeawayFingerprintText(trigger, recommendation)
	if text == "" {
		return ""
	}
	sketch := Simhash64(text)
	return fmt.Sprintf("%s%0*x", TakeawayFingerprintPrefix, takeawayFingerprintHexLength, sketch)
}

// ParseTakeawayFingerprint returns the sketch of a stored fingerprint. Only
// the exact form TakeawayFingerprint writes is accepted.
func ParseTakeawayFingerprint(fingerprint string) (uint64, error) {
	digits, ok := strings.CutPrefix(fingerprint, TakeawayFingerprintPrefix)
	if !ok || len(digits) != takeawayFingerprintHexLength || !isLowerHex(digits) {
		return 0, newTakeawayError(TakeawayCodeInvalidFingerprint, "takeaway.fingerprint",
			fmt.Sprintf("%q must be %s followed by %d lowercase hex characters",
				fingerprint, TakeawayFingerprintPrefix, takeawayFingerprintHexLength))
	}
	sketch, err := strconv.ParseUint(digits, 16, 64)
	if err != nil {
		return 0, newTakeawayError(TakeawayCodeInvalidFingerprint, "takeaway.fingerprint", err.Error())
	}
	return sketch, nil
}

// TakeawayFingerprintDistance returns the Hamming distance of two stored
// fingerprints. A distance of at most TakeawayReinforceDistance means the
// second takeaway reinforces the first (when project and polarity match).
func TakeawayFingerprintDistance(a, b string) (int, error) {
	left, err := ParseTakeawayFingerprint(a)
	if err != nil {
		return 0, err
	}
	right, err := ParseTakeawayFingerprint(b)
	if err != nil {
		return 0, err
	}
	return HammingDistance(left, right), nil
}

// TakeawayFingerprintStale reports whether t's stored fingerprint differs from
// the one its trigger and recommendation give now, for example after a change
// of NormalizeDedupText. A store or doctor refreshes such a value with
// NormalizeTakeaway; Validate accepts it.
// A takeaway whose text normalises to nothing is never reported stale.
func TakeawayFingerprintStale(t Takeaway) bool {
	current := TakeawayFingerprint(t.Trigger, t.Recommendation)
	return current != "" && t.Fingerprint != current
}
