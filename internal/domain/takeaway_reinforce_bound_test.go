package domain

import (
	"slices"
	"testing"
)

func TestIsSingleReinforcement(t *testing.T) {
	current := testTakeaway()
	extra := TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: "0123456789abcdef0123456789abcdef01234567"}
	cases := map[string]struct {
		change func(*Takeaway)
		want   bool
	}{
		"nothing changes":          {change: func(*Takeaway) {}, want: true},
		"one new session, seen +1": {change: func(t *Takeaway) { t.Seen++; t.ReinforcedBy = []string{"session-two"} }, want: true},
		"evidence only added":      {change: func(t *Takeaway) { t.Evidence = append(slices.Clone(t.Evidence), extra) }, want: true},
		"seen without a session":   {change: func(t *Takeaway) { t.Seen++ }, want: false},
		"seen far above":           {change: func(t *Takeaway) { t.Seen = 1000000; t.ReinforcedBy = []string{"session-two"} }, want: false},
		"two new sessions": {change: func(t *Takeaway) {
			t.Seen += 2
			t.ReinforcedBy = []string{"session-two", "session-three"}
		}, want: false},
		"the producer again": {change: func(t *Takeaway) { t.Seen++; t.ReinforcedBy = []string{testProducer} }, want: false},
		"evidence removed":   {change: func(t *Takeaway) { t.Evidence = t.Evidence[:1] }, want: false},
		"evidence replaced":  {change: func(t *Takeaway) { t.Evidence = []TakeawayEvidence{extra} }, want: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			next := current
			next.ReinforcedBy = slices.Clone(current.ReinforcedBy)
			tc.change(&next)
			// Act
			got := IsSingleReinforcement(current, next)
			// Assert
			if got != tc.want {
				t.Fatalf("IsSingleReinforcement = %v, want %v (next seen %d by %v evidence %v)", got, tc.want, next.Seen, next.ReinforcedBy, next.Evidence)
			}
		})
	}
}
