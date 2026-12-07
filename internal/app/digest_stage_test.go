package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// writeDistinctMemories writes n distinct memories to the fixture's file.
func writeDistinctMemories(t *testing.T, m *memoryFixture, n int) {
	t.Helper()
	texts := make([]string, n)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	m.write(t, texts...)
}

// TestProposalDigestAllWithoutLimitScansEveryItem: a store larger than the
// default cap is scanned whole by an unbounded --all digest, while an
// explicit limit (or the default of a capped caller) still truncates.
func TestProposalDigestAllWithoutLimitScansEveryItem(t *testing.T) {
	// Arrange
	ctx := context.Background()
	m := newMemoryFixture(t)
	total := app.DefaultProposalDigestLimit + 1
	writeDistinctMemories(t, m, total)
	m.run(t)
	base := app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true}

	// Act
	unbounded := base
	unbounded.Unbounded = true
	whole, err := m.app.ProposalDigest(ctx, unbounded)
	if err != nil {
		t.Fatal(err)
	}
	limited := base
	limited.Limit = app.DefaultProposalDigestLimit
	capped, err := m.app.ProposalDigest(ctx, limited)
	if err != nil {
		t.Fatal(err)
	}
	byDefault, err := m.app.ProposalDigest(ctx, base)
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if whole.Counts.Scanned != total || whole.Counts.Truncated || whole.Counts.Created != total {
		t.Fatalf("unbounded counts = %+v, want %d scanned and proposed, not truncated", whole.Counts, total)
	}
	for name, digest := range map[string]app.ProposalDigest{"explicit limit": capped, "default limit": byDefault} {
		if digest.Counts.Scanned != app.DefaultProposalDigestLimit || !digest.Counts.Truncated {
			t.Fatalf("%s counts = %+v, want %d scanned and truncated", name, digest.Counts, app.DefaultProposalDigestLimit)
		}
	}
}

func TestProposalDigestUnboundedUsageErrors(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	cases := map[string]app.ProposalDigestOptions{
		"without all": {ConnectionID: "mem", ProjectID: "demo", Unbounded: true},
		"with limit":  {ConnectionID: "mem", ProjectID: "demo", All: true, Unbounded: true, Limit: 3},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			_, err := m.app.ProposalDigest(context.Background(), opts)

			// Assert
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want a validation error", err)
			}
		})
	}
}

// TestUnifyVerifyStageFollowsTheMigration walks one store through the
// migration stages and checks the digest numbers and both stage gates.
func TestUnifyVerifyStageFollowsTheMigration(t *testing.T) {
	// Arrange
	ctx := context.Background()
	m := newMemoryFixture(t)
	writeDistinctMemories(t, m, 5)
	m.run(t)
	m.run(t)
	a := unifyApp(t, m, nil)
	lineIDs := []string{"m-000", "m-001", "m-002", "m-003", "m-004"}
	type stage struct {
		notProposed, pending int
		proposed, promoted   string
	}
	steps := []struct {
		name   string
		act    func(t *testing.T)
		expect stage
	}{
		{"before the digest", func(*testing.T) {}, stage{5, 0, app.VerifyFail, app.VerifyFail}},
		{"after a truncated digest write", func(t *testing.T) {
			if _, err := a.ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true, Limit: 3, Write: true}); err != nil {
				t.Fatal(err)
			}
		}, stage{2, 3, app.VerifyFail, app.VerifyFail}},
		{"after a full digest write", func(t *testing.T) {
			if _, err := a.ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true, Unbounded: true, Write: true}); err != nil {
				t.Fatal(err)
			}
		}, stage{0, 5, app.VerifyPass, app.VerifyFail}},
		{"after a partial promotion", func(t *testing.T) {
			promote(t, a, m, lineIDs[0])
			promote(t, a, m, lineIDs[1])
		}, stage{0, 3, app.VerifyPass, app.VerifyFail}},
		{"after promoting or dismissing the rest", func(t *testing.T) {
			promote(t, a, m, lineIDs[2])
			promote(t, a, m, lineIDs[3])
			if _, err := a.Promote(ctx, app.PromoteOptions{
				ProposalID: domain.ProposalID("demo", "mem", m.id(lineIDs[4])), ProjectID: "demo", Dismiss: true,
			}); err != nil {
				t.Fatal(err)
			}
		}, stage{0, 0, app.VerifyPass, app.VerifyPass}},
	}
	for _, step := range steps {
		// Act
		step.act(t)
		proposed := runVerify(t, a, m, app.UnifyVerifyOptions{ExpectStage: app.VerifyStageProposed})
		promoted := runVerify(t, a, m, app.UnifyVerifyOptions{ExpectStage: " Promoted "})
		plain := runVerify(t, a, m, app.UnifyVerifyOptions{})

		// Assert
		digest := expectStatus(t, plain, app.VerifyDigestReconciles, app.VerifyPass)
		if digest.Numbers["not_proposed"] != step.expect.notProposed || digest.Numbers["pending"] != step.expect.pending ||
			digest.Numbers["would_propose"] != step.expect.notProposed+step.expect.pending {
			t.Fatalf("%s: digest numbers = %v, want not_proposed=%d pending=%d", step.name, digest.Numbers,
				step.expect.notProposed, step.expect.pending)
		}
		if waiting := step.expect.notProposed+step.expect.pending > 0; waiting != strings.Contains(digest.Detail, "yet") {
			t.Fatalf("%s: digest detail %q does not match the progress", step.name, digest.Detail)
		}
		for _, result := range []app.UnifyVerifyResult{proposed, promoted} {
			if checkOf(t, result, app.VerifyStage).Numbers["not_proposed"] != step.expect.notProposed {
				t.Fatalf("%s: stage numbers = %v", step.name, checkOf(t, result, app.VerifyStage).Numbers)
			}
		}
		expectStatus(t, proposed, app.VerifyStage, step.expect.proposed)
		expectStatus(t, promoted, app.VerifyStage, step.expect.promoted)
		if (step.expect.promoted == app.VerifyFail) == promoted.Passed {
			t.Fatalf("%s: a failed stage check must fail the result (passed = %v)", step.name, promoted.Passed)
		}
		for _, check := range plain.Checks {
			if check.ID == app.VerifyStage {
				t.Fatalf("%s: the stage check ran without --expect-stage", step.name)
			}
		}
	}
}

func TestUnifyVerifyStageUsageErrors(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	m.write(t, distinctMemory(1))
	a := unifyApp(t, m, nil)
	cases := map[string]app.UnifyVerifyOptions{
		"unknown stage":    {ExpectStage: "imported"},
		"with fingerprint": {ExpectStage: app.VerifyStageProposed, FingerprintOnly: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			_, err := a.UnifyVerify(context.Background(), verifyOptions(t, m, opts))

			// Assert
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want a validation error", err)
			}
		})
	}
}
