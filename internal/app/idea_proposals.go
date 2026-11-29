package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ideaProposalConfidence is the fixed heuristic of an agent proposal. It is
// informational only: no proposal is ever auto-accepted.
const ideaProposalConfidence = 0.5

// ideaProposalExternalDigest is the hex length of the content digest that
// names an idea proposal.
const ideaProposalExternalDigest = 16

// IdeaProposalInput is one agent proposal of an idea (K5). ProjectID is the
// agent's project; Due accepts a phrase, YYYY-MM-DD or RFC3339 and is
// resolved now, so a later accept keeps the date the agent meant.
type IdeaProposalInput struct {
	ProjectID string
	Title     string
	Due       string
	Priority  string
	Body      string
}

// IdeaProposalResult is the stored proposal. Already reports that the same
// content was proposed before; a rejected proposal stays rejected.
type IdeaProposalResult struct {
	Proposal domain.Proposal
	Already  bool
}

// ProposeIdea writes an idea proposal into the Inbox proposal queue. It never
// creates an idea: the owner accepts (Promote) or rejects (Dismiss) it. The
// content is redacted before it is stored, like ingested source text.
func (a *App) ProposeIdea(ctx context.Context, input IdeaProposalInput) (IdeaProposalResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return IdeaProposalResult{}, err
	}
	if a.deps.Proposals == nil {
		return IdeaProposalResult{}, notImplemented("propose idea: proposal store")
	}
	if err := a.requireStore(); err != nil {
		return IdeaProposalResult{}, err
	}
	// A proposal into a protected project could never be accepted (accept
	// runs AddIdea without AllowProtected), so it is refused here, both for
	// the selector as given and for the resolved canonical id.
	if err := a.checkProtectedSelector(input.ProjectID, ports.RecordIdea, strings.TrimSpace(input.Title), false); err != nil {
		return IdeaProposalResult{}, err
	}
	project, _, err := a.resolveIdeaProject(ctx, input.ProjectID)
	if err != nil {
		return IdeaProposalResult{}, err
	}
	sections, err := a.ideaProposalSections(input)
	if err != nil {
		return IdeaProposalResult{}, err
	}
	title := sections[0].Body
	if err := a.checkProtectedSelector(project.ID, ports.RecordIdea, title, false); err != nil {
		return IdeaProposalResult{}, err
	}
	// Accept runs AddIdea, so the idea limits apply now: an oversized
	// proposal is refused at propose time, never queued to fail on accept.
	if err := a.checkIdeaProposalLimits(sections); err != nil {
		return IdeaProposalResult{}, err
	}
	externalID := ideaProposalExternalID(sections)
	proposal := domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion,
		ProjectID:     project.ID,
		ID:            domain.ProposalID(project.ID, domain.IdeaProposalConnectionID, externalID),
		Kind:          domain.ProposalIdea,
		Rule:          domain.IdeaProposalRule,
		Confidence:    ideaProposalConfidence,
		ConnectionID:  domain.IdeaProposalConnectionID,
		ExternalID:    externalID,
		Title:         title,
		Sections:      sections,
	}.WithPayloadHash()
	if err := proposal.Validate(); err != nil {
		return IdeaProposalResult{}, err
	}
	existing, err := a.deps.Proposals.Get(ctx, project.ID, proposal.ID)
	switch {
	case err == nil:
		return IdeaProposalResult{Proposal: existing, Already: true}, nil
	case !errors.Is(err, domain.ErrNotFound):
		return IdeaProposalResult{}, fmt.Errorf("load proposal %s: %w", proposal.ID, err)
	}
	stored, err := a.deps.Proposals.Put(ctx, proposal)
	if err != nil {
		return IdeaProposalResult{}, fmt.Errorf("write proposal %s: %w", proposal.ID, err)
	}
	return IdeaProposalResult{Proposal: stored}, nil
}

// checkIdeaProposalLimits applies the configured idea limits to the title
// and body a later accept would write. The domain caps (title 200 code
// points) are already enforced by ValidateIdeaProposalSections.
func (a *App) checkIdeaProposalLimits(sections []domain.ProposalSection) error {
	fields, err := domain.ParseIdeaProposalSections(sections)
	if err != nil {
		return err
	}
	content := ideaWriteContent(domain.Idea{Title: fields.Title, Body: fields.Body})
	if violations := limitViolations(a.cfg.EffectiveLimits(), content); len(violations) > 0 {
		return violations[0]
	}
	return nil
}

// ideaProposalSections redacts and normalizes the input into ordered
// sections, Title first. Optional fields are omitted when empty.
func (a *App) ideaProposalSections(input IdeaProposalInput) ([]domain.ProposalSection, error) {
	title, _ := RedactIngest(strings.TrimSpace(input.Title))
	body, _ := RedactIngest(input.Body)
	sections := []domain.ProposalSection{{Heading: domain.IdeaProposalTitle, Body: strings.TrimSpace(title)}}
	if due := strings.TrimSpace(input.Due); due != "" {
		normalized, err := normalizeIdeaProposalDue(due, a.now())
		if err != nil {
			return nil, err
		}
		sections = append(sections, domain.ProposalSection{Heading: domain.IdeaProposalDue, Body: normalized})
	}
	if priority := strings.ToLower(strings.TrimSpace(input.Priority)); priority != "" {
		if _, err := domain.ParseIdeaPriority(priority); err != nil {
			return nil, err
		}
		sections = append(sections, domain.ProposalSection{Heading: domain.IdeaProposalPriority, Body: priority})
	}
	if strings.TrimSpace(body) != "" {
		sections = append(sections, domain.ProposalSection{Heading: domain.IdeaProposalBody, Body: body})
	}
	if err := domain.ValidateIdeaProposalSections(sections); err != nil {
		return nil, err
	}
	return sections, nil
}

// normalizeIdeaProposalDue resolves a phrase, YYYY-MM-DD or RFC3339 to the
// stored form: a calendar date or an RFC3339 instant with its offset.
func normalizeIdeaProposalDue(due string, now time.Time) (string, error) {
	when, err := domain.ParseIdeaUntil(due, now, time.Local)
	if err != nil {
		return "", domain.NewValidationError("idea.due",
			fmt.Sprintf("%q: want today, tomorrow, YYYY-MM-DD, RFC3339 or a phrase such as \"fri 9:00\", \"in 3 days\"", due))
	}
	if when.DueAt != nil {
		return when.DueAt.Format(time.RFC3339), nil
	}
	return when.DueDate, nil
}

// ideaProposalExternalID names a proposal by its content, so an agent retry
// returns the same proposal instead of a duplicate, and a rejected idea is
// not reopened by proposing it again.
func ideaProposalExternalID(sections []domain.ProposalSection) string {
	hash := sha256.New()
	for _, section := range sections {
		hash.Write([]byte(section.Heading))
		hash.Write([]byte{0})
		hash.Write([]byte(section.Body))
		hash.Write([]byte{0})
	}
	return "idea-" + hex.EncodeToString(hash.Sum(nil))[:ideaProposalExternalDigest]
}

// promoteIdea creates the idea an accepted idea proposal describes. The source
// is proposal:<id>, which also makes the promotion idempotent.
func (a *App) promoteIdea(ctx context.Context, proposal domain.Proposal, title string, allowProtected bool) (PromoteRecord, error) {
	fields, err := domain.ParseIdeaProposalSections(proposal.Sections)
	if err != nil {
		return PromoteRecord{}, err
	}
	if strings.TrimSpace(title) == "" {
		title = fields.Title
	}
	result, err := a.AddIdea(ctx, IdeaInput{
		ProjectID:      proposal.ProjectID,
		Title:          title,
		Body:           fields.Body,
		Priority:       fields.Priority,
		DueAt:          fields.DueAt,
		DueDate:        fields.DueDate,
		Source:         &domain.IdeaSource{Type: domain.IdeaSourceProposal, ID: proposal.ID},
		Provenance:     domain.Provenance{Origin: domain.OriginAgent, Reviewed: true, Trust: domain.TrustStated},
		AllowProtected: allowProtected,
		fromProposal:   true,
	})
	if err != nil {
		return PromoteRecord{}, fmt.Errorf("create idea from proposal %s: %w", proposal.ID, err)
	}
	return PromoteRecord{Kind: domain.ProposalIdea, ID: result.Idea.ID, Title: result.Idea.Title}, nil
}

// findPromotedIdea scans the project's ideas for source proposal:<id>, live
// first and then trashed: a crash after the idea write, a trash of that idea
// and a re-accept must find it instead of creating a second idea.
func (a *App) findPromotedIdea(ctx context.Context, projectID, proposalID string) (PromoteRecord, bool, error) {
	ideas, err := a.projectIdeas(ctx, projectID)
	if err != nil {
		return PromoteRecord{}, false, err
	}
	if lister, ok := a.deps.Store.(ports.TrashedIdeaLister); ok {
		trashed, err := lister.ListTrashedIdeas(ctx, projectID)
		if err != nil {
			return PromoteRecord{}, false, err
		}
		ideas = append(ideas, trashed...)
	}
	for _, idea := range ideas {
		if idea.Source != nil && idea.Source.Type == domain.IdeaSourceProposal && idea.Source.ID == proposalID {
			return PromoteRecord{Kind: domain.ProposalIdea, ID: idea.ID, Title: idea.Title}, true, nil
		}
	}
	return PromoteRecord{}, false, nil
}
