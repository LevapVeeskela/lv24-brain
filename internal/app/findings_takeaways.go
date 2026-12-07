package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Review findings about takeaways (spec S2 §5, §7, §8; WP3b). They come after
// every other finding. Messages carry ids and counters only, never the
// takeaway text: findings reach context and session start, and a proposed
// takeaway is unreviewed agent text.
const (
	// FindingTakeawayProposed is a proposed takeaway waiting for review.
	FindingTakeawayProposed FindingKind = "takeaway-proposed"
	// FindingTakeawayUnhelpful is a takeaway later sessions reported as
	// misleading at least takeawayUnhelpfulDown times and never as helpful.
	FindingTakeawayUnhelpful FindingKind = "takeaway-unhelpful"
	// FindingTakeawayContradiction is a pair of takeaways that say opposite
	// things about one trigger.
	FindingTakeawayContradiction FindingKind = "takeaway-contradiction"
	// FindingTakeawayUnreadable reports that the takeaways could not be read
	// for review, or that some takeaway files were skipped.
	FindingTakeawayUnreadable FindingKind = "takeaway-unreadable"
)

const (
	// takeawaySurfaceSeen is the seen count from which a proposed takeaway
	// is listed first (§5).
	takeawaySurfaceSeen = 3
	// takeawayUnhelpfulDown is the helpful.down count that, with no up vote,
	// suggests retirement (§8).
	takeawayUnhelpfulDown = 3
	// takeawayReviewLimit bounds the proposed takeaways listed one by one.
	takeawayReviewLimit = 20
	// TakeawayProposedOverflowEvidence is the stable evidence key of the one
	// finding that counts the proposed takeaways past takeawayReviewLimit.
	TakeawayProposedOverflowEvidence = "takeaway-proposed-overflow"
	// TakeawayStoreEvidence is the evidence key of a takeaway-unreadable
	// finding about the store itself.
	TakeawayStoreEvidence = "takeaway-store"
	// takeawayReviewNext is the hint of a proposed takeaway: a person decides.
	takeawayReviewNext = "a person reviews it with `brain takeaway accept|reject %s`"
)

// takeawayFindings lists the takeaway findings of a project, global takeaways
// included: proposed ones (seen >= 3 first), then unhelpful ones. Without a
// takeaway store (server mode) there are none. Reading the takeaways never
// fails the review: a store error is one takeaway-unreadable finding and no
// other takeaway finding, and skipped files are one more such finding with
// their count and paths. Neither carries takeaway text.
func (a *App) takeawayFindings(ctx context.Context, projectID string) []Finding {
	if a.deps.Takeaways == nil || projectID == "" {
		return nil
	}
	takeaways, problems, err := a.deps.Takeaways.ListTakeaways(ctx, ports.TakeawayFilter{ProjectID: projectID, IncludeGlobal: true})
	if err != nil {
		return []Finding{newFinding(FindingTakeawayUnreadable,
			"takeaways could not be read for review, so no takeaway finding is listed; run `brain doctor`",
			TakeawayStoreEvidence)}
	}
	findings := proposedTakeawayFindings(takeaways)
	findings = append(findings, unhelpfulTakeawayFindings(takeaways)...)
	findings = append(findings, takeawayContradictionFindings(takeawayContradictionPairs(takeaways))...)
	if len(problems) > 0 {
		findings = append(findings, a.takeawayProblemFinding(problems))
	}
	return findings
}

// takeawayProblemFinding counts the skipped takeaway files and names the
// first maxListedProblems of them by path.
func (a *App) takeawayProblemFinding(problems []ports.RecordProblem) Finding {
	listed := make([]string, 0, maxListedProblems)
	for _, problem := range problems[:min(len(problems), maxListedProblems)] {
		listed = append(listed, a.displayPath(problem.Path))
	}
	return newFinding(FindingTakeawayUnreadable,
		fmt.Sprintf("%d takeaway files were skipped because they could not be read: %s", len(problems), strings.Join(listed, "; ")),
		strings.Join(listed, ", "))
}

// proposedTakeawayFindings lists the proposed takeaways in store order
// (updated_at descending), those seen in at least takeawaySurfaceSeen
// sessions first, at most takeawayReviewLimit, then one finding for the rest.
func proposedTakeawayFindings(takeaways []domain.Takeaway) []Finding {
	proposed := make([]domain.Takeaway, 0)
	for _, takeaway := range takeaways {
		if takeaway.Status == domain.TakeawayProposed {
			proposed = append(proposed, takeaway)
		}
	}
	slices.SortStableFunc(proposed, func(x, y domain.Takeaway) int {
		return boolRank(y.Seen >= takeawaySurfaceSeen) - boolRank(x.Seen >= takeawaySurfaceSeen)
	})
	findings := make([]Finding, 0, min(len(proposed), takeawayReviewLimit+1))
	for i, takeaway := range proposed {
		if i == takeawayReviewLimit {
			findings = append(findings, newFinding(FindingTakeawayProposed,
				fmt.Sprintf("%d more proposed takeaways wait for review; list them with `brain takeaway list --status proposed`",
					len(proposed)-i), TakeawayProposedOverflowEvidence))
			break
		}
		findings = append(findings, newFinding(FindingTakeawayProposed,
			fmt.Sprintf("proposed %s takeaway %s (%s, %s, origin %s, seen in %d sessions) waits for review",
				takeaway.Polarity, takeaway.ID, takeaway.Category, takeawayScopeLabel(takeaway), takeaway.Origin, takeaway.Seen),
			takeaway.ID).withFixHint(fmt.Sprintf(takeawayReviewNext, takeaway.ID)))
	}
	return findings
}

func boolRank(value bool) int {
	if value {
		return 1
	}
	return 0
}

func takeawayScopeLabel(takeaway domain.Takeaway) string {
	if takeaway.ProjectID == "" {
		return string(domain.TakeawayScopeGlobal)
	}
	return string(takeaway.Scope) + " " + takeaway.ProjectID
}

// unhelpfulTakeawayFindings suggests retiring an accepted takeaway (or
// rejecting a proposed one) that later sessions marked misleading at least
// takeawayUnhelpfulDown times and never helpful.
func unhelpfulTakeawayFindings(takeaways []domain.Takeaway) []Finding {
	var findings []Finding
	for _, takeaway := range takeaways {
		if takeaway.Helpful.Down < takeawayUnhelpfulDown || takeaway.Helpful.Up != 0 {
			continue
		}
		verb := ""
		switch takeaway.Status {
		case domain.TakeawayAccepted:
			verb = "retire"
		case domain.TakeawayProposed:
			verb = "reject"
		default:
			continue
		}
		findings = append(findings, newFinding(FindingTakeawayUnhelpful,
			fmt.Sprintf("%s takeaway %s was reported misleading %d times and never helpful; %s it if it no longer holds",
				takeaway.Status, takeaway.ID, takeaway.Helpful.Down, verb),
			takeaway.ID).withFixHint("brain takeaway "+verb+" "+takeaway.ID))
	}
	return findings
}

// takeawayContradictionFindings turns pairs of contradicting takeaways (same
// trigger, opposite recommendation or polarity) into review findings, one per
// pair, in the order given. A pair with an empty id is skipped.
func takeawayContradictionFindings(pairs [][2]domain.Takeaway) []Finding {
	findings := make([]Finding, 0, len(pairs))
	for _, pair := range pairs {
		first, second := pair[0], pair[1]
		if first.ID == "" || second.ID == "" {
			continue
		}
		findings = append(findings, newFinding(FindingTakeawayContradiction,
			fmt.Sprintf("takeaways %s (%s, %s) and %s (%s, %s) look like opposite lessons for the same trigger",
				first.ID, first.Polarity, first.Status, second.ID, second.Polarity, second.Status),
			first.ID+", "+second.ID))
	}
	return findings
}
