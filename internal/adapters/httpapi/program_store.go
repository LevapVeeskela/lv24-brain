package httpapi

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ProgramStore persists the program kinds of S4 §8: relations (migration
// 0017), takeaways with their votes and status trail (0018) and proposals
// (0019).
//
// Visibility (S4 §5) is applied by the store to every read, through
// ports.RecordReaderFromContext, before LIMIT:
//
//   - a relation is returned only when both of its records exist and pass the
//     reader's filter, so a relation never reveals a record the reader cannot
//     see (its id, its kind or that it exists);
//   - a takeaway passes the filter like a knowledge record (visibility and
//     created_by);
//   - a proposal is private to its owner: another user's proposal passes only
//     for a reader of other users' private records (an admin).
//
// None of these kinds writes a revision, so the revision listing and the
// event stream never carry them.
type ProgramStore interface {
	// ListRelations returns the visible relations of filter.ProjectID
	// ordered by source, target and verb.
	ListRelations(ctx context.Context, filter ports.ServerRelationFilter) ([]ports.ServerRelation, error)
	// GetRelation loads one visible relation; an invisible one is
	// domain.ErrNotFound.
	GetRelation(ctx context.Context, id int64) (ports.ServerRelation, error)
	// LookupRecords resolves knowledge record ids of projectID through the
	// reader's filter. Missing, invisible and other-project ids are absent.
	LookupRecords(ctx context.Context, projectID string, ids []string) (map[string]ports.ServerRecordRef, error)
	// ReplaceRelations deletes the relations of source whose target is in
	// replace and whose (target, verb) is not in relations, then upserts
	// relations by (source, target, verb), in one transaction. Rows of source
	// pointing at targets outside replace (those the caller cannot see, or
	// the siblings of one judged row) are kept. created_by of new rows is
	// ports.ActorIDFromContext.
	ReplaceRelations(ctx context.Context, source ports.ServerRecordRef, replace []string, relations []ports.ServerRelation) error

	// CreateTakeaway inserts a takeaway create-only: an existing id, or an
	// IdempotencyKey createdBy already used, is
	// domain.ErrConflict.
	CreateTakeaway(ctx context.Context, takeaway ports.ServerTakeaway) (ports.ServerTakeaway, error)
	// TakeawayByIdempotencyKey returns the takeaway createdBy created with
	// the derived key (RequestHash set), or domain.ErrNotFound. The owner
	// always sees their own takeaway, so no reader filter applies.
	TakeawayByIdempotencyKey(ctx context.Context, createdBy, key string) (ports.ServerTakeaway, error)
	// GetTakeaway loads one takeaway through the reader's filter.
	GetTakeaway(ctx context.Context, id string) (ports.ServerTakeaway, error)
	// ListTakeaways returns takeaways newest updated_at first, then id.
	ListTakeaways(ctx context.Context, filter ports.ServerTakeawayFilter) ([]ports.ServerTakeaway, error)
	// UpdateTakeaway applies one compare-and-swap write (see
	// ports.ServerTakeawayUpdate). It does not filter: the caller loaded and
	// authorised the takeaway first.
	UpdateTakeaway(ctx context.Context, id string, update ports.ServerTakeawayUpdate) (ports.ServerTakeaway, error)

	// ListProposals returns the proposals of one owner and project, newest
	// updated first, through the reader's filter.
	ListProposals(ctx context.Context, filter ports.ServerProposalFilter) ([]ports.ServerProposal, error)
	// GetProposal loads one proposal of ownerID through the reader's filter.
	GetProposal(ctx context.Context, ownerID, id string) (ports.ServerProposal, error)
	// WriteProposal runs plan on the stored proposal of ownerID (nil when
	// none) under a row lock and stores its result when it asks to. claim is
	// the caller's promotion claim ("" for none): while another unexpired
	// claim holds the proposal the write is ports.ErrProposalClaimed.
	WriteProposal(ctx context.Context, ownerID, id, claim string, plan domain.ProposalPlan) (ports.ServerProposal, error)
	// ClaimProposal is the compare-and-set promotion claim: it sets the
	// claim of ownerID's proposal id in projectID to token until until when
	// no other unexpired claim holds it (the same token extends its own
	// claim), else ports.ErrProposalClaimed. A missing proposal, or one of
	// another project, is domain.ErrNotFound. Expiry uses the store clock.
	ClaimProposal(ctx context.Context, ownerID, projectID, id, token string, until time.Time) error
	// ReleaseProposal clears the claim of ownerID's proposal when token
	// holds it; any other state is left alone without an error.
	ReleaseProposal(ctx context.Context, ownerID, id, token string) error
	// PromoteProposal is the one-call promotion of ownerID's proposal (S5
	// §5.4): under the proposal's lock and the claim rules of WriteProposal
	// it re-reads the proposal, runs plan and, unless plan answers Already,
	// writes the record plan built (as the actor, with the write visibility
	// of ctx) and marks the proposal promoted to it, atomically: an error
	// writes nothing.
	PromoteProposal(ctx context.Context, ownerID, id, claim string, plan ports.ProposalPromotionPlan) (ports.ServerProposalPromotion, error)
}

// Listing caps of the program routes.
const (
	defaultProgramListLimit = 200
	maxProgramListLimit     = 500
	// maxRelationGraph bounds the relations read to check a new relation
	// list for cycles; a project with more visible relations is checked on
	// the first maxRelationGraph.
	maxRelationGraph = 10000
	// maxRelationsPerRecord bounds the relation list of one record.
	maxRelationsPerRecord = 100
)

// clampProgramLimit applies the default and the maximum page size.
func clampProgramLimit(limit int) int {
	switch {
	case limit <= 0:
		return defaultProgramListLimit
	case limit > maxProgramListLimit:
		return maxProgramListLimit
	default:
		return limit
	}
}

// takeawayFilterAllows is the project part of ports.ServerTakeawayFilter for
// one takeaway (the in-memory store; PostgreSQL has the same predicate).
func takeawayFilterAllows(filter ports.ServerTakeawayFilter, takeaway ports.ServerTakeaway) bool {
	project := takeaway.ProjectID
	if filter.ProjectID != "" && project != filter.ProjectID && !(project == "" && filter.IncludeGlobal) {
		return false
	}
	if filter.Scope != "" && takeaway.Scope != filter.Scope {
		return false
	}
	if filter.CreatedBy != "" && takeaway.CreatedBy != filter.CreatedBy {
		return false
	}
	if matches := filter.SessionMatches(); len(matches) > 0 && !slices.ContainsFunc(matches, func(m ports.TakeawaySessionMatch) bool {
		return m.Matches(takeaway.Session, takeaway.Harness)
	}) {
		return false
	}
	if filter.Polarity != "" && takeaway.Polarity != filter.Polarity {
		return false
	}
	if filter.Status != "" && takeaway.Status != filter.Status {
		return false
	}
	if filter.Query != "" && !takeawayMatchesQuery(takeaway.Takeaway, filter.Query) {
		return false
	}
	// The project limits apply to the caller's own takeaways too: owning a
	// takeaway lifts the visibility rule only (the reader's filter), never
	// the token's project allow-list or NoGlobal.
	if project == "" {
		return !filter.NoGlobal
	}
	if len(filter.Allowed) > 0 && !slices.Contains(filter.Allowed, project) {
		return false
	}
	if slices.Contains(filter.Unreadable, project) && takeaway.Visibility.Effective() != domain.VisibilityOrg {
		return false
	}
	return true
}

// takeawayMatchesQuery is the memory store's stand-in for PostgreSQL
// websearch_to_tsquery('simple', query) over the trigger, the recommendation
// and the body: lowercase whole words, no stemming; words are ANDed, a bare
// "or" separates alternatives, a leading "-" excludes a word and quotes are
// ignored. A query without a word matches nothing.
func takeawayMatchesQuery(takeaway domain.Takeaway, query string) bool {
	words := takeawayWords(takeaway)
	for _, group := range strings.Split(" "+strings.ToLower(query)+" ", " or ") {
		need, matches := 0, true
		for _, field := range strings.Fields(group) {
			excluded := strings.HasPrefix(field, "-")
			for _, word := range strings.FieldsFunc(field, isNotWordRune) {
				need++
				if words[word] == excluded {
					matches = false
				}
			}
		}
		if need > 0 && matches {
			return true
		}
	}
	return false
}

// takeawayWords is the lowercase word set of the searched fields.
func takeawayWords(takeaway domain.Takeaway) map[string]bool {
	words := map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(takeaway.Trigger+" "+takeaway.Recommendation+" "+takeaway.Body), isNotWordRune) {
		words[word] = true
	}
	return words
}

// takeawayQueryRank orders the memory store's search hits as ts_rank_cd
// roughly does in PostgreSQL: the number of distinct query words (not the
// excluded ones, not the "or" separator) the takeaway holds.
func takeawayQueryRank(takeaway domain.Takeaway, query string) int {
	words := takeawayWords(takeaway)
	seen := map[string]bool{}
	rank := 0
	for _, field := range strings.Fields(strings.ToLower(query)) {
		if field == "or" || strings.HasPrefix(field, "-") {
			continue
		}
		for _, word := range strings.FieldsFunc(field, isNotWordRune) {
			if words[word] && !seen[word] {
				seen[word] = true
				rank++
			}
		}
	}
	return rank
}

func isNotWordRune(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}
