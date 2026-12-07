package dataset

import (
	"fmt"
	"math"
)

// Split thresholds. A group is assigned to a split as a whole, so one very
// large group (a long session, a busy topic) can push the actual validation
// share far from the requested one or empty validation altogether.
const (
	// DefaultMaxSplitDeviation is the largest accepted difference, in
	// percentage points, between the actual and the requested validation
	// share.
	DefaultMaxSplitDeviation = 5
	// DefaultMaxGroupShare is the largest accepted share, in percent of the
	// examples, of one group.
	DefaultMaxGroupShare = 25
	// DefaultSplitCheckMinExamples: smaller datasets are not checked, their
	// shares are noise.
	DefaultSplitCheckMinExamples = 100
)

// SplitPolicy configures the split check. Zero values take the defaults. A
// breach is a warning in the manifest and the card; with Fail set the build
// fails with ErrSplitImbalance instead.
type SplitPolicy struct {
	MaxDeviation  int  `json:"maxDeviation"`
	MaxGroupShare int  `json:"maxGroupShare"`
	MinExamples   int  `json:"minExamples"`
	Fail          bool `json:"fail"`
}

func (p SplitPolicy) withDefaults() SplitPolicy {
	if p.MaxDeviation == 0 {
		p.MaxDeviation = DefaultMaxSplitDeviation
	}
	if p.MaxGroupShare == 0 {
		p.MaxGroupShare = DefaultMaxGroupShare
	}
	if p.MinExamples == 0 {
		p.MinExamples = DefaultSplitCheckMinExamples
	}
	return p
}

// SplitStats describes the split as built. Percentages have two decimals.
type SplitStats struct {
	Groups                  int         `json:"groups"`
	LargestGroup            int         `json:"largestGroup"`
	LargestGroupPercent     float64     `json:"largestGroupPercent"`
	ValidationPercentActual float64     `json:"validationPercentActual"`
	Policy                  SplitPolicy `json:"policy"`
}

func percent(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return math.Round(float64(part)*10000/float64(whole)) / 100
}

// splitStats measures the split and returns the warnings of the policy.
func splitStats(c Counts, sizes map[string]int, requested int, policy SplitPolicy) (SplitStats, []string) {
	st := SplitStats{Groups: len(sizes), Policy: policy}
	for _, n := range sizes {
		st.LargestGroup = max(st.LargestGroup, n)
	}
	st.LargestGroupPercent = percent(st.LargestGroup, c.Examples)
	st.ValidationPercentActual = percent(c.Validation, c.Examples)
	warnings := []string{}
	if c.Examples < policy.MinExamples {
		return st, warnings
	}
	if dev := math.Abs(st.ValidationPercentActual - float64(requested)); dev > float64(policy.MaxDeviation) {
		warnings = append(warnings, fmt.Sprintf("validation share is %.2f%%, requested %d%% (more than %d points apart)",
			st.ValidationPercentActual, requested, policy.MaxDeviation))
	}
	if st.LargestGroupPercent > float64(policy.MaxGroupShare) {
		warnings = append(warnings, fmt.Sprintf("the largest group holds %.2f%% of the examples (more than %d%%)",
			st.LargestGroupPercent, policy.MaxGroupShare))
	}
	return st, warnings
}
