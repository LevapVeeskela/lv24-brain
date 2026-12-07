package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Proposal review heuristics (Phase 4.1). They are report-only: `review --fix`
// never promotes, dismisses or rewrites a proposal; a person or agent decides.
const (
	FindingProposalStale        FindingKind = "proposal-stale"
	FindingProposalOrphan       FindingKind = "proposal-orphan"
	FindingProposalContradicted FindingKind = "proposal-contradicted"
)

const (
	// proposalStaleAfter is the age at which an unrefreshed candidate looks
	// stale even when its source item is unchanged.
	proposalStaleAfter = 14 * 24 * time.Hour
	// proposalReviewLimit caps the proposal list rendered by review.
	proposalReviewLimit = 20
)

// ProposalListItem is one pending candidate as review lists it. It carries no
// source body: proposals stay out of context and search. The health fields are
// filled by ListProposals, which inspects the source for the review inbox;
// review leaves them empty.
type ProposalListItem struct {
	ID           string
	ProjectID    string
	ExternalID   string
	Kind         domain.ProposalKind
	Title        string
	Rule         string
	Confidence   float64
	Status       domain.ProposalStatus
	ConnectionID string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	// Stale, Orphan, LocalOnly and HealthReason mirror proposalSourceHealth.
	Stale        bool
	Orphan       bool
	LocalOnly    bool
	HealthReason string
	// SnoozedUntil is the instant the candidate returns to the inbox; zero
	// means it is not snoozed. Snoozed reports that the instant is still in
	// the future.
	SnoozedUntil time.Time
	Snoozed      bool
	// NearDuplicateOf is the curated record a memory candidate nearly
	// repeats; review can merge into it instead of promoting.
	NearDuplicateOf string
	// Body, BodyTruncated, BodyTokens and MaxTokens are set only when the
	// listing asked for bodies.
	Body          string
	BodyTruncated bool
	BodyTokens    int
	MaxTokens     int
}

// proposalSourceHealth is the freshness verdict shared by review and
// promotion. Findings prefer Orphan over Stale; --force still allows either
// for a deliberate promotion.
type proposalSourceHealth struct {
	Stale     bool
	Orphan    bool
	LocalOnly bool
	Reason    string
}

// proposalSourceHealth inspects the source connection and item of one
// proposal. Adapters without the raw zone skip the checks they cannot do.
func (a *App) proposalSourceHealth(ctx context.Context, proposal domain.Proposal) (proposalSourceHealth, error) {
	return a.proposalSourceHealthWith(ctx, proposal, nil)
}

// proposalSourceHealthWith is proposalSourceHealth with the proposal's
// connection already loaded by the caller (bulk promotion loads it once per
// run). known is used only when its id is the proposal's connection id; nil
// loads the connection.
func (a *App) proposalSourceHealthWith(ctx context.Context, proposal domain.Proposal,
	known *domain.Connection) (proposalSourceHealth, error) {
	health := proposalSourceHealth{}
	updated := proposal.UpdatedAt
	if updated.IsZero() {
		updated = proposal.CreatedAt
	}
	if !updated.IsZero() {
		age := a.now().Sub(updated)
		if age > proposalStaleAfter {
			health.Stale = true
			health.Reason = fmt.Sprintf("not refreshed for %d days", int(age.Hours()/24))
		}
	}
	if proposal.StatusOrPending() == domain.ProposalStale {
		health.Stale = true
		if health.Reason == "" {
			health.Reason = "marked stale"
		}
	}
	if proposal.Kind == domain.ProposalIdea {
		// An agent idea proposal has no source connection or item to go
		// stale, orphaned or local-only, and it does not age out: only an
		// explicit stale status counts.
		explicit := proposalSourceHealth{}
		if proposal.StatusOrPending() == domain.ProposalStale {
			explicit.Stale, explicit.Reason = true, "marked stale"
		}
		return explicit, nil
	}

	connection := domain.Connection{ID: proposal.ConnectionID}
	if a.deps.Connections == nil {
		// No descriptor and no connection record: be conservative and treat
		// the source as local-only.
		health.LocalOnly = true
	} else {
		loaded, err := a.loadProposalConnection(ctx, proposal.ConnectionID, known)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			health.Orphan = true
			health.LocalOnly = true
			health.Reason = fmt.Sprintf("source connection %q is gone", proposal.ConnectionID)
			return health, nil
		case err != nil:
			return health, err
		default:
			connection = loaded
			health.LocalOnly = connectionLocalOnly(loaded)
			if len(loaded.Projects) > 0 && !slices.Contains(loaded.Projects, proposal.ProjectID) {
				health.Orphan = true
				health.Reason = fmt.Sprintf("source connection %q no longer feeds project %q", loaded.ID, proposal.ProjectID)
				return health, nil
			}
		}
	}

	if a.deps.Items == nil {
		return health, nil
	}
	item, err := a.deps.Items.Get(ctx, domain.ItemRef{ConnectionID: proposal.ConnectionID, ExternalID: proposal.ExternalID})
	switch {
	case errors.Is(err, domain.ErrNotFound):
		health.Orphan = true
		health.Reason = fmt.Sprintf("source item %q is gone", proposal.ExternalID)
		return health, nil
	case err != nil:
		return health, err
	case item.Deleted:
		health.Orphan = true
		health.Reason = fmt.Sprintf("source item %q is tombstoned", proposal.ExternalID)
		return health, nil
	}
	if item.ProjectID != "" && item.ProjectID != proposal.ProjectID {
		health.Orphan = true
		health.Reason = fmt.Sprintf("source item moved to project %q", item.ProjectID)
		return health, nil
	}

	match, ok := matchProposalRule(connection, item)
	if !ok {
		health.Stale = true
		health.Reason = "source item no longer matches a digest rule"
		return health, nil
	}
	rebuilt, err := buildProposal(proposal.ProjectID, connection, item, match)
	if err != nil {
		health.Stale = true
		health.Reason = "source item cannot be rebuilt safely"
		return health, nil
	}
	// NearDuplicateOf is not part of PayloadHash (domain.Proposal), so the
	// marker set at digest time never makes a candidate stale.
	payload := proposal.PayloadHash
	if payload == "" {
		payload = proposal.WithPayloadHash().PayloadHash
	}
	if rebuilt.PayloadHash != payload {
		health.Stale = true
		health.Reason = "source item changed since the digest"
	}
	return health, nil
}

// connectionLocalOnly applies the documented precedence: an explicit
// connection override, then the provider descriptor default. An unknown
// provider is treated as local-only so promotion errs on the safe side.
func connectionLocalOnly(connection domain.Connection) bool {
	if connection.Publish != "" {
		return connection.Publish == domain.PublishLocalOnly
	}
	entry, err := connectorbuild.Builtin().Lookup(connection.Provider)
	if err != nil {
		return true
	}
	return entry.Descriptor.DefaultPublish == domain.PublishLocalOnly
}

// pendingProposalCount returns how many candidates wait for a decision. A
// snoozed candidate is not waiting: it returns on its own when the snooze comes
// due.
func (a *App) pendingProposalCount(ctx context.Context, projectID string) (int, error) {
	_, count, err := a.PendingProposals(ctx, projectID)
	if err != nil {
		return 0, fmt.Errorf("list proposals: %w", err)
	}
	return count, nil
}

// listPendingProposals returns pending and stale candidates newest first.
func (a *App) listPendingProposals(ctx context.Context, projectID string) ([]domain.Proposal, error) {
	if a.deps.Proposals == nil {
		return nil, nil
	}
	return a.deps.Proposals.List(ctx, projectID, ports.ProposalListOptions{
		Statuses: []domain.ProposalStatus{domain.ProposalPending, domain.ProposalStale},
	})
}

// proposalListItems converts proposals for review, capping the list while
// keeping the total count.
func proposalListItems(proposals []domain.Proposal, limit int, now time.Time) ([]ProposalListItem, int) {
	total := len(proposals)
	if limit > 0 && len(proposals) > limit {
		proposals = proposals[:limit]
	}
	items := make([]ProposalListItem, 0, len(proposals))
	for _, proposal := range proposals {
		items = append(items, proposalListItem(proposal, now))
	}
	return items, total
}

// proposalListItem is the listing form of one candidate.
func proposalListItem(proposal domain.Proposal, now time.Time) ProposalListItem {
	return ProposalListItem{
		ID:           proposal.ID,
		ProjectID:    proposal.ProjectID,
		ExternalID:   proposal.ExternalID,
		Kind:         proposal.Kind,
		Title:        proposal.Title,
		Rule:         proposal.Rule,
		Confidence:   proposal.Confidence,
		Status:       proposal.StatusOrPending(),
		ConnectionID: proposal.ConnectionID,
		CreatedAt:    proposal.CreatedAt,
		UpdatedAt:    proposal.UpdatedAt,
		SnoozedUntil: proposal.SnoozedUntil,
		Snoozed:      proposal.IsSnoozed(now),

		NearDuplicateOf: proposal.NearDuplicateOf,
	}
}

// ProposalFindings computes proposal-stale, proposal-orphan and
// proposal-contradicted findings. Review calls it explicitly; Findings and
// Context stay curated-only so they do not pay raw item reads.
func (a *App) ProposalFindings(ctx context.Context, projectID string) ([]Finding, error) {
	if a.deps.Proposals == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	proposals, err := a.listPendingProposals(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list proposals: %w", err)
	}
	if len(proposals) == 0 {
		return nil, nil
	}
	decisions, err := a.listDecisions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	attempts, err := a.listAttempts(ctx, projectID)
	if err != nil {
		return nil, err
	}

	var findings []Finding
	now := a.now()
	for _, proposal := range proposals {
		if proposal.IsSnoozed(now) {
			// A snoozed candidate is deliberately deferred; reporting it now
			// would defeat the snooze. It returns to this scan when due.
			continue
		}
		health, err := a.proposalSourceHealth(ctx, proposal)
		if err != nil {
			return nil, err
		}
		switch {
		case health.Orphan:
			findings = append(findings, newFinding(FindingProposalOrphan,
				fmt.Sprintf("proposal %q has no usable source: %s; dismiss it with `brain promote %s --dismiss`",
					SummarizeLine(proposal.Title, 80), health.Reason, proposal.ID),
				proposal.ID))
			continue
		case health.Stale:
			findings = append(findings, newFinding(FindingProposalStale,
				fmt.Sprintf("proposal %q is stale (%s); confirm it with `brain promote %s --force` or dismiss it",
					SummarizeLine(proposal.Title, 80), health.Reason, proposal.ID),
				proposal.ID))
			continue
		}
		if evidence := proposalContradiction(proposal, decisions, attempts); evidence != "" {
			findings = append(findings, newFinding(FindingProposalContradicted,
				fmt.Sprintf("proposal %q matches a later decision or failed attempt; confirm it or dismiss it",
					SummarizeLine(proposal.Title, 80)),
				evidence))
		}
	}
	return findings, nil
}

// proposalContradiction looks for an accepted decision or an attempt written
// after the proposal with a similar title. Attempts record failed approaches,
// so any later similar attempt may contradict the candidate.
func proposalContradiction(proposal domain.Proposal, decisions []domain.Decision, attempts []domain.Attempt) string {
	for _, decision := range decisions {
		if decision.Status != domain.DecisionAccepted || !decision.CreatedAt.After(proposal.CreatedAt) {
			continue
		}
		if similar(proposal.Title, decision.Title) {
			return decision.ID
		}
	}
	for _, attempt := range attempts {
		if !attempt.CreatedAt.After(proposal.CreatedAt) {
			continue
		}
		if similar(proposal.Title, attempt.Title) {
			return attempt.ID
		}
	}
	return ""
}

// proposalSourceRef builds the provenance recorded on a promoted record.
func proposalSourceRef(proposal domain.Proposal) *domain.SourceRef {
	source := &domain.SourceRef{
		ProjectID:    proposal.ProjectID,
		ConnectionID: proposal.ConnectionID,
		ExternalID:   proposal.ExternalID,
		ProposalID:   proposal.ID,
		Confidence:   proposal.Confidence,
	}
	for _, citation := range proposal.Citations {
		if citation.ItemKey != "" {
			source.ItemKey = citation.ItemKey
		}
		if source.URL == "" && citation.URL != "" {
			source.URL = citation.URL
		}
		if source.ObservedAt.IsZero() && !citation.ObservedAt.IsZero() {
			source.ObservedAt = citation.ObservedAt
		}
	}
	return source
}

// proposalSection returns the first section with the given heading.
func proposalSection(proposal domain.Proposal, heading string) string {
	for _, section := range proposal.Sections {
		if strings.EqualFold(strings.TrimSpace(section.Heading), heading) {
			return section.Body
		}
	}
	return ""
}

// proposalNoteBody keeps the bounded source excerpt and appends the ordered
// sections so a promoted note does not lose provenance.
func proposalNoteBody(proposal domain.Proposal) string {
	var out strings.Builder
	out.WriteString(proposal.Body)
	for _, section := range proposal.Sections {
		if strings.TrimSpace(section.Body) == "" {
			continue
		}
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		fmt.Fprintf(&out, "## %s\n\n%s", section.Heading, section.Body)
	}
	return out.String()
}

// loadProposalConnection returns known when it is the connection asked for,
// otherwise it loads the connection.
func (a *App) loadProposalConnection(ctx context.Context, connectionID string, known *domain.Connection) (domain.Connection, error) {
	if known != nil && known.ID == connectionID {
		return *known, nil
	}
	return a.deps.Connections.Get(ctx, connectionID)
}
