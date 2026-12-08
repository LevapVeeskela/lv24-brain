package app

import (
	"strings"
	"testing"
)

// TestStageCheckFailsOnATruncatedDryRun: a dry run that stopped at its limit
// did not see every item, so neither stage can be confirmed, even when the
// counts it did see look finished.
func TestStageCheckFailsOnATruncatedDryRun(t *testing.T) {
	// Arrange
	counts := ProposalDigestCounts{Scanned: 3, Skipped: 3, Truncated: true}

	for _, stage := range []string{VerifyStageProposed, VerifyStagePromoted} {
		// Act
		check := stageCheck(counts, 0, stage)

		// Assert
		if check.ID != VerifyStage || check.Status != VerifyFail || !strings.Contains(check.Detail, "stopped at its limit") {
			t.Fatalf("%s: check = %+v", stage, check)
		}
	}
}

// TestStageCheckAgreesWithMigrationStage: the stage check and the report's
// stage use one definition: the open (stored pending and stale) proposals,
// not the digest's view of their items. A pending proposal whose memory is now
// a duplicate keeps the stage at proposed in both.
func TestStageCheckAgreesWithMigrationStage(t *testing.T) {
	cases := []struct {
		name   string
		counts ProposalDigestCounts
		open   int
		stage  string
	}{
		{"nothing proposed yet", ProposalDigestCounts{Scanned: 2, Created: 2}, 0, StageIncomplete},
		{"leftover duplicate proposal", ProposalDigestCounts{Scanned: 2, Duplicates: 1, Skipped: 1}, 1, StageProposed},
		{"all promoted or dismissed", ProposalDigestCounts{Scanned: 2, Duplicates: 1, Skipped: 1}, 0, StagePromoted},
		{"truncated", ProposalDigestCounts{Scanned: 2, Skipped: 2, Truncated: true}, 0, StageIncomplete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			stage := MigrationStage(notProposed(tc.counts), tc.open, tc.counts.Truncated)
			proposed := stageCheck(tc.counts, tc.open, VerifyStageProposed)
			promoted := stageCheck(tc.counts, tc.open, VerifyStagePromoted)

			// Assert
			if stage != tc.stage {
				t.Fatalf("stage = %q, want %q", stage, tc.stage)
			}
			wantProposed := stage == StageProposed || stage == StagePromoted
			if (proposed.Status == VerifyPass) != wantProposed || (promoted.Status == VerifyPass) != (stage == StagePromoted) {
				t.Fatalf("proposed = %+v, promoted = %+v for stage %q", proposed, promoted, stage)
			}
			if promoted.Numbers["pending"] != tc.open {
				t.Fatalf("pending = %d, want %d", promoted.Numbers["pending"], tc.open)
			}
		})
	}
}
