package app

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Review-side use cases of takeaways (spec S2 §7, WP3b): status changes by a
// person, promotion to global/takeaways and listing for the surfaces. Every
// write goes through takeawayStore, so it is indexed; in server mode the store
// is the server's (S4 §8).

// Stable refusal codes of the takeaway review use cases. They are reported
// through domain.TakeawayError, so domain.TakeawayErrorCodeOf reads them like
// the domain codes.
const (
	// TakeawayCodeNotAccepted refuses to promote a takeaway that is not
	// accepted.
	TakeawayCodeNotAccepted domain.TakeawayErrorCode = "not_accepted"
	// TakeawayCodeAlreadyGlobal refuses to promote a global takeaway.
	TakeawayCodeAlreadyGlobal domain.TakeawayErrorCode = "already_global"
	// TakeawayCodeInvalidReason refuses a status reason that is not one line
	// of at most MaxTakeawayReasonRunes characters.
	TakeawayCodeInvalidReason domain.TakeawayErrorCode = "invalid_reason"
	// TakeawayCodePromoteHarnessScope refuses to promote a harness-scoped
	// takeaway: only scope project is promotable.
	TakeawayCodePromoteHarnessScope domain.TakeawayErrorCode = "harness_scope"
	// TakeawayCodePromoteMatchesRejected refuses a promotion whose global
	// copy (same fingerprint and polarity) was rejected by a person.
	TakeawayCodePromoteMatchesRejected domain.TakeawayErrorCode = "matches_rejected"
)

const (
	// MaxTakeawayReasonRunes bounds the reason of a status change.
	MaxTakeawayReasonRunes = 300
	// DefaultTakeawayListLimit and MaxTakeawayListLimit bound ListTakeaways.
	DefaultTakeawayListLimit = 50
	MaxTakeawayListLimit     = 500

	// takeawayJournalReasonField is the journal field of a status reason.
	// Journal rendering prints the title only, so the reason never reaches a
	// journal or catchup line.
	takeawayJournalReasonField = "reason"
)

func takeawayOpError(code domain.TakeawayErrorCode, field, message string) error {
	return &domain.TakeawayError{Code: code, Field: field, Message: message}
}

// TakeawayStatusOptions is a status change.
//
// ProjectID is an optional selector; empty looks in every project and in
// global/takeaways (an id stored in two places is the store's conflict).
// Status is accepted, rejected or retired. Reason is optional, one line.
// ExpectedUpdatedAt, when set, is the revision the caller read; otherwise
// the revision read here is used for the compare-and-swap.
//
// Reviewer is a trusted parameter set by the surface, never by the caller's
// input: the CLI passes domain.TakeawayReviewerHuman; MCP and other agent
// surfaces pass domain.TakeawayReviewerAuto and never human. Empty is a
// validation error. auto follows the domain rule: it may only accept, and an
// auto accept is unreviewed with trust inferred.
type TakeawayStatusOptions struct {
	ProjectID         string
	ID                string
	Status            domain.TakeawayStatus
	Reviewer          domain.TakeawayReviewer
	Reason            string
	ExpectedUpdatedAt time.Time
}

// TakeawayStatusResult is the takeaway after the change. Reason is the
// redacted reason as the journal recorded it.
type TakeawayStatusResult struct {
	Takeaway domain.Takeaway       `json:"takeaway"`
	Previous domain.TakeawayStatus `json:"previous"`
	Reason   string                `json:"reason,omitempty"`
}

// SetTakeawayStatus accepts, rejects or retires a takeaway
// (domain.ApplyTakeawayTransition with opts.Reviewer). A forbidden move
// returns the domain code invalid_transition; a missing reviewer or an auto
// move other than accept returns invalid_reviewer; a stale revision returns
// domain.RevisionConflictError. The takeaway has no reason field and its text
// is never edited: the reason goes to a journal field only.
func (a *App) SetTakeawayStatus(ctx context.Context, opts TakeawayStatusOptions) (TakeawayStatusResult, error) {
	store, err := a.takeawayStore()
	if err != nil {
		return TakeawayStatusResult{}, err
	}
	if err := validateTakeawayTarget(opts.Status); err != nil {
		return TakeawayStatusResult{}, err
	}
	if err := validateTakeawayReviewer(opts.Reviewer, opts.Status); err != nil {
		return TakeawayStatusResult{}, err
	}
	reason, err := takeawayReason(opts.Reason)
	if err != nil {
		return TakeawayStatusResult{}, err
	}
	current, err := a.readTakeaway(ctx, store, opts.ProjectID, opts.ID)
	if err != nil {
		return TakeawayStatusResult{}, err
	}
	expected := opts.ExpectedUpdatedAt
	if expected.IsZero() {
		expected = current.UpdatedAt
	}
	now := a.now()
	updated, err := store.MutateTakeaway(ctx, current.ProjectID, current.ID, expected, func(t *domain.Takeaway) error {
		next, err := domain.ApplyTakeawayTransition(*t, opts.Status, opts.Reviewer, now)
		if err != nil {
			return err
		}
		*t = next
		return nil
	})
	if updated.ID == "" {
		return TakeawayStatusResult{}, err
	}
	result := TakeawayStatusResult{Takeaway: updated, Previous: current.Status, Reason: reason}
	if journalErr := a.journalTakeawayStatus(ctx, updated, reason); journalErr != nil && err == nil {
		err = journalErr
	}
	return result, err
}

// validateTakeawayTarget accepts the three statuses a person may set.
// proposed is a known status but never a target, so it is a forbidden move.
func validateTakeawayTarget(status domain.TakeawayStatus) error {
	switch {
	case !status.Valid():
		return takeawayOpError(domain.TakeawayCodeUnknownStatus, "takeaway.status",
			fmt.Sprintf("must be accepted, rejected or retired, got %q", status))
	case status == domain.TakeawayProposed:
		return takeawayOpError(domain.TakeawayCodeInvalidTransition, "takeaway.status",
			"a takeaway cannot move back to proposed")
	}
	return nil
}

// validateTakeawayReviewer requires a known reviewer and applies the domain
// rule before anything is read: auto may only accept.
func validateTakeawayReviewer(reviewer domain.TakeawayReviewer, status domain.TakeawayStatus) error {
	switch {
	case !reviewer.Valid():
		return takeawayOpError(domain.TakeawayCodeInvalidReviewer, "takeaway.reviewer",
			fmt.Sprintf("must be human or auto, got %q", reviewer))
	case reviewer == domain.TakeawayReviewerAuto && status != domain.TakeawayAccepted:
		return takeawayOpError(domain.TakeawayCodeInvalidReviewer, "takeaway.reviewer",
			fmt.Sprintf("auto may only accept, not move to %q; a person decides that", status))
	}
	return nil
}

// takeawayReason trims, checks and redacts a status reason. Empty is allowed.
func takeawayReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", nil
	}
	if !utf8.ValidString(reason) || strings.IndexFunc(reason, domain.IsHiddenOrBreakingRune) >= 0 ||
		utf8.RuneCountInString(reason) > MaxTakeawayReasonRunes {
		return "", takeawayOpError(TakeawayCodeInvalidReason, "takeaway.reason", fmt.Sprintf(
			"must be one line of valid UTF-8 without control or format characters, at most %d characters",
			MaxTakeawayReasonRunes))
	}
	redacted, _ := RedactIngest(reason)
	return redacted, nil
}

// readTakeaway validates the id and reads the takeaway, resolving an optional
// project selector first.
func (a *App) readTakeaway(ctx context.Context, store ports.TakeawayStore, projectSelector, id string) (domain.Takeaway, error) {
	id = strings.TrimSpace(id)
	if !domain.IsTakeawayID(id) {
		return domain.Takeaway{}, takeawayOpError(domain.TakeawayCodeInvalidID, "takeaway.id",
			fmt.Sprintf("%q is not a takeaway id", id))
	}
	owner, err := a.takeawayProject(ctx, projectSelector)
	if err != nil {
		return domain.Takeaway{}, err
	}
	return store.GetTakeaway(ctx, owner, id)
}

// takeawayProject resolves an optional project selector to a registered
// project id; empty and "auto" select none.
func (a *App) takeawayProject(ctx context.Context, selector string) (string, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" || selector == "auto" {
		return "", nil
	}
	project, err := a.explicitIdeaProject(ctx, selector)
	if err != nil {
		return "", err
	}
	return project.ID, nil
}

// journalTakeawayStatus writes the journal status line of a takeaway. The
// title is "takeaway <status> <id>" and holds no takeaway text; the reason,
// when one was given, is a journal field that journal and catchup rendering
// do not print.
func (a *App) journalTakeawayStatus(ctx context.Context, takeaway domain.Takeaway, reason string) error {
	title := "takeaway " + string(takeaway.Status) + " " + takeaway.ID
	if err := a.journalTakeaway(ctx, takeaway.ProjectID, takeaway.ID, title, reason); err != nil {
		return fmt.Errorf("takeaway %s was updated but the journal append failed: %w", takeaway.ID, err)
	}
	return nil
}

// journalTakeaway appends a takeaway status line; a non-empty reason goes to
// the reason field. A nil journal (server mode) is not an error.
func (a *App) journalTakeaway(ctx context.Context, projectID, id, title, reason string) error {
	if a.deps.Journal == nil {
		return nil
	}
	entry := ports.JournalEntry{
		Time: a.now(), Event: JournalStatus, User: a.JournalUser(), Project: projectID, ID: id, Title: title,
	}
	if reason != "" {
		entry.Fields = map[string]string{takeawayJournalReasonField: reason}
	}
	return a.deps.Journal.Append(ctx, entry)
}

// TakeawayPromoteResult is the global copy of a promoted takeaway. Created is
// false when an earlier global copy is returned; Accepted is true when that
// copy was proposed and this promotion accepted it.
type TakeawayPromoteResult struct {
	Takeaway domain.Takeaway `json:"takeaway"`
	SourceID string          `json:"sourceId"`
	Created  bool            `json:"created"`
	Accepted bool            `json:"accepted"`
}

// PromoteTakeaway copies an accepted project takeaway to global/takeaways
// with a new id, scope global, status accepted by a person (reviewed, trust
// verified). Text, polarity, category, confidence, evidence, producer
// attribution and the counters seen, helpful and reinforced_by are kept;
// created_at is now. The source stays as it is.
//
// reviewer is trusted like TakeawayStatusOptions.Reviewer and must be human:
// promotion is a person's decision only. A harness-scoped takeaway is refused
// (harness_scope). An earlier global copy with the same fingerprint and
// polarity decides first: accepted is returned as it is; proposed is
// accepted by the person and returned (Accepted true); rejected refuses the
// promotion (matches_rejected); retired is ignored and a new copy is made.
func (a *App) PromoteTakeaway(ctx context.Context, id string, reviewer domain.TakeawayReviewer) (TakeawayPromoteResult, error) {
	store, err := a.takeawayStore()
	if err != nil {
		return TakeawayPromoteResult{}, err
	}
	if reviewer != domain.TakeawayReviewerHuman {
		return TakeawayPromoteResult{}, takeawayOpError(domain.TakeawayCodeInvalidReviewer, "takeaway.reviewer",
			fmt.Sprintf("only a person promotes a takeaway, got reviewer %q", reviewer))
	}
	source, err := a.readTakeaway(ctx, store, "", id)
	if err != nil {
		return TakeawayPromoteResult{}, err
	}
	if err := promotable(source); err != nil {
		return TakeawayPromoteResult{}, err
	}
	existing, found, err := globalCopyOf(ctx, store, source)
	if err != nil {
		return TakeawayPromoteResult{}, err
	}
	if found {
		return a.reuseGlobalCopy(ctx, store, source, existing)
	}
	global, err := globalTakeawayCopy(source, a.now())
	if err != nil {
		return TakeawayPromoteResult{}, err
	}
	stored, err := store.CreateTakeaway(ctx, global)
	if stored.ID == "" {
		return TakeawayPromoteResult{}, err
	}
	result := TakeawayPromoteResult{Takeaway: stored, SourceID: source.ID, Created: true}
	if journalErr := a.journalPromotion(ctx, source, stored); journalErr != nil && err == nil {
		err = journalErr
	}
	return result, err
}

// reuseGlobalCopy applies the earlier-copy rule to the copy globalCopyOf
// chose: accepted is returned, proposed is accepted by the person, rejected
// is refused.
func (a *App) reuseGlobalCopy(ctx context.Context, store ports.TakeawayStore, source, existing domain.Takeaway) (TakeawayPromoteResult, error) {
	result := TakeawayPromoteResult{Takeaway: existing, SourceID: source.ID}
	switch existing.Status {
	case domain.TakeawayAccepted:
		return result, nil
	case domain.TakeawayRejected:
		return TakeawayPromoteResult{}, takeawayOpError(TakeawayCodePromoteMatchesRejected, "takeaway.id", fmt.Sprintf(
			"global takeaway %s with the same text was rejected; a person reopens or retires it first", existing.ID))
	}
	now := a.now()
	accepted, err := store.MutateTakeaway(ctx, "", existing.ID, existing.UpdatedAt, func(t *domain.Takeaway) error {
		next, err := domain.ApplyTakeawayTransition(*t, domain.TakeawayAccepted, domain.TakeawayReviewerHuman, now)
		if err != nil {
			return err
		}
		*t = next
		return nil
	})
	if accepted.ID == "" {
		return TakeawayPromoteResult{}, err
	}
	result.Takeaway, result.Accepted = accepted, true
	if journalErr := a.journalTakeawayStatus(ctx, accepted, ""); journalErr != nil && err == nil {
		err = journalErr
	}
	if journalErr := a.journalPromotion(ctx, source, accepted); journalErr != nil && err == nil {
		err = journalErr
	}
	return result, err
}

// journalPromotion writes "takeaway promoted <source> <global>": ids only.
func (a *App) journalPromotion(ctx context.Context, source, global domain.Takeaway) error {
	title := "takeaway promoted " + source.ID + " " + global.ID
	if err := a.journalTakeaway(ctx, source.ProjectID, source.ID, title, ""); err != nil {
		return fmt.Errorf("takeaway %s was promoted but the journal append failed: %w", source.ID, err)
	}
	return nil
}

func promotable(source domain.Takeaway) error {
	switch {
	case source.Scope == domain.TakeawayScopeGlobal || source.ProjectID == "":
		return takeawayOpError(TakeawayCodeAlreadyGlobal, "takeaway.scope",
			fmt.Sprintf("takeaway %s is already global", source.ID))
	case source.Scope != domain.TakeawayScopeProject:
		return takeawayOpError(TakeawayCodePromoteHarnessScope, "takeaway.scope",
			fmt.Sprintf("only a project takeaway is promoted, %s has scope %s", source.ID, source.Scope))
	case source.Status != domain.TakeawayAccepted:
		return takeawayOpError(TakeawayCodeNotAccepted, "takeaway.status",
			fmt.Sprintf("only an accepted takeaway is promoted, %s is %s", source.ID, source.Status))
	}
	return nil
}

// globalCopyOf finds the earlier global copy that decides a promotion: same
// fingerprint and polarity, retired copies ignored, accepted before proposed
// before rejected (newest first within a status, by the store order).
func globalCopyOf(ctx context.Context, store ports.TakeawayStore, source domain.Takeaway) (domain.Takeaway, bool, error) {
	globals, _, err := store.ListTakeaways(ctx, ports.TakeawayFilter{
		Scope: domain.TakeawayScopeGlobal, Polarity: source.Polarity,
	})
	if err != nil {
		return domain.Takeaway{}, false, fmt.Errorf("list global takeaways: %w", err)
	}
	for _, status := range []domain.TakeawayStatus{domain.TakeawayAccepted, domain.TakeawayProposed, domain.TakeawayRejected} {
		for _, global := range globals {
			if global.ProjectID == "" && global.Fingerprint == source.Fingerprint && global.Status == status {
				return global, true, nil
			}
		}
	}
	return domain.Takeaway{}, false, nil
}

// globalTakeawayCopy builds the accepted global copy of source at now.
func globalTakeawayCopy(source domain.Takeaway, now time.Time) (domain.Takeaway, error) {
	draft := domain.TakeawayDraft{
		Polarity: source.Polarity, Category: source.Category, Scope: domain.TakeawayScopeGlobal,
		Trigger: source.Trigger, Recommendation: source.Recommendation, Confidence: source.Confidence,
		Origin: source.Origin, Session: source.Session, Harness: source.Harness, Model: source.Model,
		Evidence: source.Evidence, Body: source.Body,
	}
	global, err := domain.NewTakeaway(draft, now)
	if err != nil {
		return domain.Takeaway{}, err
	}
	global.Seen, global.Helpful = source.Seen, source.Helpful
	global.ReinforcedBy = append([]string(nil), source.ReinforcedBy...)
	global, err = domain.ApplyTakeawayTransition(global, domain.TakeawayAccepted, domain.TakeawayReviewerHuman, now)
	if err != nil {
		return domain.Takeaway{}, err
	}
	global = domain.NormalizeTakeaway(global)
	return global, global.Validate()
}

// TakeawayListOptions filters ListTakeaways. ProjectID is an optional
// selector: empty lists every project and global/takeaways; a project lists
// that project, plus global/takeaways when IncludeGlobal is set. Polarity,
// Status and Scope are exact matches. Limit <= 0 is DefaultTakeawayListLimit,
// at most MaxTakeawayListLimit.
type TakeawayListOptions struct {
	ProjectID     string
	IncludeGlobal bool
	Polarity      domain.TakeawayPolarity
	Status        domain.TakeawayStatus
	Scope         domain.TakeawayScope
	Limit         int
}

// TakeawayListResult is one list of takeaways in the store order (updated_at
// descending, then id) and the files the store skipped.
type TakeawayListResult struct {
	Takeaways []domain.Takeaway     `json:"takeaways"`
	Problems  []ports.RecordProblem `json:"problems"`
}

// ListTakeaways lists takeaways for the surfaces (brain_reflect list,
// `brain takeaway list`, the local API).
func (a *App) ListTakeaways(ctx context.Context, opts TakeawayListOptions) (TakeawayListResult, error) {
	store, err := a.takeawayStore()
	if err != nil {
		return TakeawayListResult{}, err
	}
	filter, err := a.takeawayFilter(ctx, opts)
	if err != nil {
		return TakeawayListResult{}, err
	}
	takeaways, problems, err := store.ListTakeaways(ctx, filter)
	if err != nil {
		return TakeawayListResult{}, fmt.Errorf("list takeaways: %w", err)
	}
	if takeaways == nil {
		takeaways = []domain.Takeaway{}
	}
	if problems == nil {
		problems = []ports.RecordProblem{}
	}
	return TakeawayListResult{Takeaways: takeaways, Problems: problems}, nil
}

// takeawayFilter validates the list options and builds the store filter.
func (a *App) takeawayFilter(ctx context.Context, opts TakeawayListOptions) (ports.TakeawayFilter, error) {
	if opts.Polarity != "" && !opts.Polarity.Valid() {
		return ports.TakeawayFilter{}, takeawayOpError(domain.TakeawayCodeUnknownPolarity, "takeaway.polarity",
			fmt.Sprintf("must be positive or negative, got %q", opts.Polarity))
	}
	if opts.Status != "" && !opts.Status.Valid() {
		return ports.TakeawayFilter{}, takeawayOpError(domain.TakeawayCodeUnknownStatus, "takeaway.status",
			fmt.Sprintf("must be proposed, accepted, rejected or retired, got %q", opts.Status))
	}
	if opts.Scope != "" && !opts.Scope.Valid() {
		return ports.TakeawayFilter{}, takeawayOpError(domain.TakeawayCodeInvalidScope, "takeaway.scope",
			fmt.Sprintf("must be project, harness or global, got %q", opts.Scope))
	}
	project, err := a.takeawayProject(ctx, opts.ProjectID)
	if err != nil {
		return ports.TakeawayFilter{}, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultTakeawayListLimit
	}
	return ports.TakeawayFilter{
		ProjectID: project, IncludeGlobal: opts.IncludeGlobal, Scope: opts.Scope,
		Polarity: opts.Polarity, Status: opts.Status, Limit: min(limit, MaxTakeawayListLimit),
	}, nil
}
