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
		check := stageCheck(counts, stage)

		// Assert
		if check.ID != VerifyStage || check.Status != VerifyFail || !strings.Contains(check.Detail, "stopped at its limit") {
			t.Fatalf("%s: check = %+v", stage, check)
		}
	}
}
