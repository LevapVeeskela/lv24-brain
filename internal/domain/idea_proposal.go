package domain

import (
	"fmt"
	"strings"
	"time"
)

// Idea proposals (K5). An agent proposes an idea into the owner's Inbox; the
// owner accepts or rejects it there. The proposal carries the idea fields as
// ordered sections, so the existing Inbox renders it like any other candidate.
const (
	// IdeaProposalConnectionID is the reserved source of every idea proposal.
	// An agent proposal has no external item, so the connection is synthetic
	// and the source-health checks of digest proposals do not apply.
	IdeaProposalConnectionID = "agent"
	// IdeaProposalRule names the rule of an agent-proposed idea.
	IdeaProposalRule = "agent-propose"

	// Idea proposal section headings. Title is required; the rest are
	// optional. Due is stored normalized: YYYY-MM-DD (all-day) or RFC3339.
	IdeaProposalTitle    = "Title"
	IdeaProposalDue      = "Due"
	IdeaProposalPriority = "Priority"
	IdeaProposalBody     = "Body"
)

// IdeaProposalFields are the idea values one idea proposal maps to.
type IdeaProposalFields struct {
	Title    string
	DueAt    *time.Time
	DueDate  string
	Priority IdeaPriority
	Body     string
}

// ValidateIdeaProposalSections checks the section set of an idea proposal:
// known headings only, a valid Title, and a normalized Due and Priority when
// present.
func ValidateIdeaProposalSections(sections []ProposalSection) error {
	_, err := ParseIdeaProposalSections(sections)
	return err
}

// ParseIdeaProposalSections maps idea proposal sections to idea fields. An
// unknown heading, a missing title, an unknown priority or a due that is not
// YYYY-MM-DD or RFC3339 is a validation error.
func ParseIdeaProposalSections(sections []ProposalSection) (IdeaProposalFields, error) {
	var fields IdeaProposalFields
	seenTitle := false
	for _, section := range sections {
		switch strings.TrimSpace(section.Heading) {
		case IdeaProposalTitle:
			title := strings.TrimSpace(section.Body)
			if err := validateIdeaTitle(title); err != nil {
				return IdeaProposalFields{}, err
			}
			fields.Title, seenTitle = title, true
		case IdeaProposalDue:
			if err := fields.parseDue(section.Body); err != nil {
				return IdeaProposalFields{}, err
			}
		case IdeaProposalPriority:
			priority := IdeaPriority(strings.TrimSpace(section.Body))
			if !priority.Valid() {
				return IdeaProposalFields{}, NewValidationError("idea.priority",
					fmt.Sprintf("unknown priority %q", section.Body))
			}
			fields.Priority = priority
		case IdeaProposalBody:
			if err := validateIdeaText("idea.body", section.Body); err != nil {
				return IdeaProposalFields{}, err
			}
			fields.Body = section.Body
		default:
			return IdeaProposalFields{}, NewValidationError("proposal.sections",
				fmt.Sprintf("unknown idea section %q (use %s, %s, %s or %s)", section.Heading,
					IdeaProposalTitle, IdeaProposalDue, IdeaProposalPriority, IdeaProposalBody))
		}
	}
	if !seenTitle {
		return IdeaProposalFields{}, NewValidationError("idea.title", "is required")
	}
	return fields, nil
}

// parseDue accepts only the normalized forms an idea stores. Natural phrases
// are resolved when the proposal is made, so accepting it weeks later keeps
// the date the agent meant.
func (f *IdeaProposalFields) parseDue(value string) error {
	due := strings.TrimSpace(value)
	if len(due) == len(IdeaDateLayout) {
		if _, err := time.Parse(IdeaDateLayout, due); err == nil {
			f.DueDate = due
			return nil
		}
	}
	timed, err := time.Parse(time.RFC3339, due)
	if err != nil {
		return NewValidationError("idea.due", fmt.Sprintf("%q: want YYYY-MM-DD or RFC3339", value))
	}
	f.DueAt = &timed
	return nil
}
