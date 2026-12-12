package domain

import (
	"fmt"
	"strings"
	"time"
)

// Promotion of a proposal into a curated record (spec S3 §4, S5 §5.4). This
// file is the single mapping from proposal fields to record fields: the CLI's
// brain promote (internal/app) and the server's one-call promotion route
// (POST /v1/proposals/{id}/promotion) both build the record here, so the two
// cannot drift apart.

// ProposalRuleMemory names the digest rule of an imported memory of another
// tool. Its promoted records stay unreviewed (quarantined).
const ProposalRuleMemory = "memory"

// ProposalStaleAfter is how long a pending proposal may go without a refresh
// before review and promotion treat it as stale.
const ProposalStaleAfter = 14 * 24 * time.Hour

// ProposalFreshness is the staleness verdict that needs only the proposal: it
// is stale when it was not refreshed for ProposalStaleAfter or its status is
// stale. An idea proposal has no source to age out, so only its explicit stale
// status counts. Source health (a removed connection or item) needs the
// machine-local connection and item stores and is not part of it.
func ProposalFreshness(proposal Proposal, now time.Time) (bool, string) {
	explicit := proposal.StatusOrPending() == ProposalStale
	if proposal.Kind == ProposalIdea {
		if explicit {
			return true, "marked stale"
		}
		return false, ""
	}
	updated := proposal.UpdatedAt
	if updated.IsZero() {
		updated = proposal.CreatedAt
	}
	if !updated.IsZero() {
		if age := now.Sub(updated); age > ProposalStaleAfter {
			return true, fmt.Sprintf("not refreshed for %d days", int(age.Hours()/24))
		}
	}
	if explicit {
		return true, "marked stale"
	}
	return false, ""
}

// ProposalRecord is the curated record a promotion writes. Exactly one of
// Note, Decision and Attempt is set; the id, the timestamps and the owner are
// the writer's.
type ProposalRecord struct {
	Kind     ProposalKind
	Note     *Note
	Decision *Decision
	Attempt  *Attempt
}

// BuildProposalRecord maps a proposal to the record of kind (decision, attempt
// or note) with the given decision status and title. ok is false for an idea
// and for an unknown kind: ideas are written by the idea store, not here.
func BuildProposalRecord(proposal Proposal, kind ProposalKind, status DecisionStatus, title string) (ProposalRecord, bool) {
	source := ProposalSourceRef(proposal)
	provenance := ProposalProvenance(proposal)
	switch kind {
	case ProposalDecision:
		return ProposalRecord{Kind: kind, Decision: &Decision{
			ProjectID:  proposal.ProjectID,
			Title:      title,
			Status:     status,
			Context:    ProposalDecisionContext(proposal),
			Evidence:   ProposalEvidence(proposal),
			Source:     source,
			Provenance: provenance,
		}}, true
	case ProposalAttempt:
		return ProposalRecord{Kind: kind, Attempt: &Attempt{
			ProjectID:  proposal.ProjectID,
			Title:      title,
			Hypothesis: ProposalAttemptHypothesis(proposal),
			Result:     ProposalSectionBody(proposal, "Result"),
			Reason:     ProposalAttemptReason(proposal),
			Source:     source,
			Provenance: provenance,
		}}, true
	case ProposalNote:
		body := ProposalNoteBody(proposal)
		if strings.TrimSpace(body) == "" {
			body = title
		}
		return ProposalRecord{Kind: kind, Note: &Note{
			ProjectID:  proposal.ProjectID,
			Title:      title,
			Body:       body,
			Source:     source,
			Provenance: provenance,
		}}, true
	}
	return ProposalRecord{}, false
}

// PromotedProvenance is the provenance of a record created from a proposal.
// Promotion is the review, so the record is reviewed; the connector stated the
// claim, so its trust is stated rather than verified.
func PromotedProvenance() Provenance {
	return Provenance{Origin: OriginConnector, Reviewed: true, Trust: TrustStated}
}

// ProposalProvenance is PromotedProvenance except for a memory proposal (spec
// S3 §4.3): an import of another tool's memory is promoted with origin import
// and stays unreviewed, so it is quarantined (kept out of trusted context)
// until a person marks it reviewed.
func ProposalProvenance(proposal Proposal) Provenance {
	if proposal.Rule == ProposalRuleMemory {
		return Provenance{Origin: OriginImport, Reviewed: false, Trust: TrustStated}
	}
	return PromotedProvenance()
}

// ProposalSourceRef builds the source reference recorded on a promoted record.
func ProposalSourceRef(proposal Proposal) *SourceRef {
	source := &SourceRef{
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

// ProposalSectionBody returns the body of the first section with the given
// heading (case-insensitive), "" when there is none.
func ProposalSectionBody(proposal Proposal, heading string) string {
	for _, section := range proposal.Sections {
		if strings.EqualFold(strings.TrimSpace(section.Heading), heading) {
			return section.Body
		}
	}
	return ""
}

// ProposalNoteBody keeps the bounded source excerpt and appends the ordered
// sections so a promoted note does not lose provenance.
func ProposalNoteBody(proposal Proposal) string {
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

// RecordKindOfID recovers the record kind from a record id prefix: a local id
// is "<kind>-...", a server id "<kind>_<hex>". fallback is returned for any
// other id.
func RecordKindOfID(recordID string, fallback ProposalKind) ProposalKind {
	for _, kind := range []ProposalKind{ProposalDecision, ProposalAttempt, ProposalNote, ProposalIdea} {
		if strings.HasPrefix(recordID, string(kind)+"-") || strings.HasPrefix(recordID, string(kind)+"_") {
			return kind
		}
	}
	return fallback
}

// RecordDedupText joins the texts two records of one kind must share to be
// exact duplicates. It is the curated claim, not its metadata: evidence,
// paths, tags and provenance may legitimately differ.
func RecordDedupText(texts ...string) string {
	return strings.Join(texts, "\n")
}

// DecisionDedupText is the exact-duplicate text of a decision.
func DecisionDedupText(decision Decision) string {
	return RecordDedupText(decision.Title, decision.Context,
		strings.Join(decision.Alternatives, " "), strings.Join(decision.Consequences, " "))
}

// AttemptDedupText is the exact-duplicate text of an attempt.
func AttemptDedupText(attempt Attempt) string {
	return RecordDedupText(attempt.Title, attempt.Hypothesis, attempt.Result, attempt.Reason)
}

// NoteDedupText is the exact-duplicate text of a note with a title.
func NoteDedupText(note Note) string {
	return RecordDedupText(note.Title, note.Body)
}

// ProposalDecisionContext is the context of a decision promoted from proposal.
func ProposalDecisionContext(proposal Proposal) string {
	for _, value := range []string{
		ProposalSectionBody(proposal, "Context"),
		ProposalSectionBody(proposal, "Hypothesis"),
		ProposalSectionBody(proposal, "Reason"),
		proposal.Body,
	} {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return proposal.Title
}

// ProposalEvidence is the evidence of a decision promoted from proposal.
func ProposalEvidence(proposal Proposal) []string {
	if evidence := strings.TrimSpace(ProposalSectionBody(proposal, "Evidence")); evidence != "" {
		return []string{evidence}
	}
	return nil
}

// ProposalAttemptHypothesis is the hypothesis of an attempt promoted from
// proposal.
func ProposalAttemptHypothesis(proposal Proposal) string {
	if hypothesis := strings.TrimSpace(ProposalSectionBody(proposal, "Hypothesis")); hypothesis != "" {
		return hypothesis
	}
	return proposal.Title
}

// ProposalAttemptReason is the reason of an attempt promoted from proposal.
func ProposalAttemptReason(proposal Proposal) string {
	var parts []string
	for _, heading := range []string{"Reason", "Evidence"} {
		if body := strings.TrimSpace(ProposalSectionBody(proposal, heading)); body != "" {
			parts = append(parts, body)
		}
	}
	if len(parts) == 0 {
		return proposal.Body
	}
	return strings.Join(parts, "\n\n")
}
