package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ideaPlanNextShown is how many next items the plan lists by name.
const ideaPlanNextShown = 3

// IdeaPlanOptions selects the project of `brain plan`; empty resolves like
// every idea command (working directory, then personal).
type IdeaPlanOptions struct {
	ProjectID string
}

// IdeaPlan is the backlog view of one project (S9 §6): what is in work, what
// is next, how much is parked, what agents added or completed for the owner
// to accept or confirm, the Inbox count, the state's next step and stuck
// claims. It is read-only.
type IdeaPlan struct {
	ProjectID     string
	ProjectSource string
	// InWork are the doing ideas, oldest claim first.
	InWork []domain.Idea
	// Next are the first open ideas in the contract order; NextCount counts
	// every open idea.
	Next      []domain.Idea
	NextCount int
	// Later counts someday ideas.
	Later int
	// FromAgents are deferred ideas the owner has not accepted.
	FromAgents []domain.Idea
	// Unconfirmed are done ideas an agent completed.
	Unconfirmed []domain.Idea
	// InboxIdeaProposals counts pending idea proposals of the project; -1
	// when this store keeps no proposal queue.
	InboxIdeaProposals int
	NextAction         string
	Active             []string
	// Stuck are doing ideas whose claim is older than the stale limit.
	Stuck []domain.Idea
}

// IdeaPlan builds the backlog view of one project.
func (a *App) IdeaPlan(ctx context.Context, opts IdeaPlanOptions) (IdeaPlan, error) {
	if _, err := a.ideaStore(); err != nil {
		return IdeaPlan{}, err
	}
	resolved, source, err := a.resolveIdeaProject(ctx, opts.ProjectID)
	if err != nil {
		return IdeaPlan{}, err
	}
	project := resolved.ID
	list, err := a.ListIdeas(ctx, IdeaListOptions{ProjectID: project, SkipProblems: true})
	if err != nil {
		return IdeaPlan{}, err
	}
	now := a.now()
	plan := IdeaPlan{
		ProjectID: project, ProjectSource: source,
		InWork: []domain.Idea{}, Next: []domain.Idea{}, FromAgents: []domain.Idea{},
		Unconfirmed: []domain.Idea{}, Stuck: []domain.Idea{}, Active: []string{},
	}
	for _, idea := range list.Ideas {
		switch idea.Status {
		case domain.IdeaDoing:
			plan.InWork = append(plan.InWork, idea)
			if claim := idea.LiveClaim(); claim != nil && claim.Stale(now) {
				plan.Stuck = append(plan.Stuck, idea)
			}
		case domain.IdeaOpen:
			plan.NextCount++
			if len(plan.Next) < ideaPlanNextShown {
				plan.Next = append(plan.Next, idea)
			}
		case domain.IdeaSomeday:
			plan.Later++
		}
		if idea.AwaitingAcceptance() {
			plan.FromAgents = append(plan.FromAgents, idea)
		}
		if idea.AwaitingConfirmation() {
			plan.Unconfirmed = append(plan.Unconfirmed, idea)
		}
	}
	sortIdeaReview(plan.InWork, ideaClaimInstant)
	plan.InboxIdeaProposals, err = a.pendingIdeaProposals(ctx, project, now)
	if err != nil {
		return IdeaPlan{}, err
	}
	if state, err := a.deps.Store.GetState(ctx, project); err == nil {
		plan.NextAction = state.NextAction
		plan.Active = append(plan.Active, state.Active...)
	} else if !errors.Is(err, domain.ErrNotFound) {
		return IdeaPlan{}, err
	}
	return plan, nil
}

// ideaClaimInstant orders in-work ideas by claim, unclaimed ones by update.
func ideaClaimInstant(idea domain.Idea) time.Time {
	if idea.Claim != nil {
		return idea.Claim.At
	}
	return ideaLastTouched(idea)
}

// pendingIdeaProposals counts the project's pending, not snoozed idea
// proposals. A store without a proposal queue reports -1.
func (a *App) pendingIdeaProposals(ctx context.Context, projectID string, now time.Time) (int, error) {
	if a.deps.Proposals == nil {
		return -1, nil
	}
	proposals, err := a.deps.Proposals.List(ctx, projectID, ports.ProposalListOptions{
		Statuses: []domain.ProposalStatus{domain.ProposalPending},
		Kind:     domain.ProposalIdea,
	})
	if err != nil {
		return 0, fmt.Errorf("list idea proposals: %w", err)
	}
	count := 0
	for _, proposal := range proposals {
		if !proposal.IsSnoozed(now) {
			count++
		}
	}
	return count, nil
}

// RenderIdeaPlan is the stable text of `brain plan` and brain_idea(plan).
func RenderIdeaPlan(plan IdeaPlan, now time.Time) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s — backlog\n", plan.ProjectID)
	section := func(label string, first string, rest ...string) {
		fmt.Fprintf(&out, "%-17s%s\n", label, first)
		for _, line := range rest {
			fmt.Fprintf(&out, "%-17s%s\n", "", line)
		}
	}
	inWork := make([]string, 0, len(plan.InWork))
	for _, idea := range plan.InWork {
		inWork = append(inWork, "▶ "+idea.Title+" · "+ideaPlanHolder(idea, now)+" · "+idea.ID)
	}
	section(fmt.Sprintf("In work (%d)", len(plan.InWork)), firstOr(inWork, "nothing"), restOf(inWork)...)
	next := make([]string, 0, len(plan.Next))
	for _, idea := range plan.Next {
		next = append(next, ideaPlanMarker(idea, now)+idea.Title+" · "+idea.ID)
	}
	if more := plan.NextCount - len(plan.Next); more > 0 {
		next = append(next, fmt.Sprintf("+%d more: brain idea list --status open", more))
	}
	section(fmt.Sprintf("Next (%d)", plan.NextCount), firstOr(next, "nothing"), restOf(next)...)
	section(fmt.Sprintf("Later (%d)", plan.Later), "brain idea list --status someday")
	section(fmt.Sprintf("From agents (%d)", len(plan.FromAgents)),
		"to accept or drop: brain idea accept --all --project "+plan.ProjectID+" · brain idea review")
	fmt.Fprintf(&out, "Done by agents, unconfirmed (%d)   brain idea confirm --all --project %s\n", len(plan.Unconfirmed), plan.ProjectID)
	inbox := "no proposal queue"
	if plan.InboxIdeaProposals >= 0 {
		inbox = fmt.Sprintf("%d idea proposals · brain promote", plan.InboxIdeaProposals)
	}
	section("Inbox", inbox)
	section("State", "next: "+orDash(plan.NextAction)+" · active: "+orDash(strings.Join(plan.Active, "; "))+" (brain state get)")
	stuck := "none"
	if len(plan.Stuck) > 0 {
		ids := make([]string, 0, len(plan.Stuck))
		for _, idea := range plan.Stuck {
			ids = append(ids, idea.ID)
		}
		stuck = fmt.Sprintf("%d claim older than %d days: %s (brain idea release <id>)",
			len(plan.Stuck), int(domain.IdeaClaimStaleAfter.Hours()/24), strings.Join(ids, ", "))
	}
	section("Stuck", stuck)
	return strings.TrimRight(out.String(), "\n")
}

// ideaPlanHolder is "holder · age" of an in-work idea.
func ideaPlanHolder(idea domain.Idea, now time.Time) string {
	if idea.Claim == nil {
		return "unclaimed"
	}
	return idea.Claim.Holder() + " · " + IdeaAge(now.Sub(idea.Claim.At))
}

// ideaPlanMarker flags an overdue, due-today or high-priority next item.
func ideaPlanMarker(idea domain.Idea, now time.Time) string {
	switch domain.IdeaDueStateAt(idea, now, time.Local) {
	case domain.IdeaDueOverdue:
		return "! overdue — "
	case domain.IdeaDueToday:
		return "! due today — "
	}
	if idea.Priority == domain.IdeaPriorityHigh {
		return "high — "
	}
	return ""
}

// IdeaAge renders a claim age in whole minutes, hours or days.
func IdeaAge(age time.Duration) string {
	switch {
	case age < time.Hour:
		return fmt.Sprintf("%d min", max(0, int(age.Minutes())))
	case age < 48*time.Hour:
		return fmt.Sprintf("%d h", int(age.Hours()))
	default:
		return fmt.Sprintf("%d d", int(age.Hours()/24))
	}
}

func firstOr(lines []string, fallback string) string {
	if len(lines) == 0 {
		return fallback
	}
	return lines[0]
}

func restOf(lines []string) []string {
	if len(lines) < 2 {
		return nil
	}
	return lines[1:]
}

func orDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "—"
	}
	return value
}
