package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Reopen (spec S8, rollback after M4): a promoted proposal whose record left
// the live records (trashed or deleted) goes back to pending, so an ordinary
// promotion creates a new record. Reopen writes no record and deletes nothing;
// it refuses while the record is live, so it can never produce a second
// record for one proposal.

// ReopenOptions selects one promoted proposal to put back into review.
type ReopenOptions struct {
	// ProposalID is the deterministic proposal id.
	ProposalID string
	// ProjectID scopes the lookup; empty searches every registered project.
	ProjectID string
	// DryRun reports what would happen without writing (and without the lock).
	DryRun bool
}

// ReopenResult is the outcome of one reopen.
type ReopenResult struct {
	// Proposal is the proposal after the reopen (before it for a dry run).
	Proposal domain.Proposal
	// Record is the promoted record the proposal pointed to; it is not live.
	// It is empty when the proposal was already pending or stale.
	Record PromoteRecord
	// MergedInto is the survivor a merge absorbed Record into, when its trash
	// copy says so.
	MergedInto string
	// ArchivedBy is the consolidation manifest that archived Record, when the
	// store can tell.
	ArchivedBy string
	// HistoryWarning is set when the merge and consolidation history could
	// not be read, so MergedInto and ArchivedBy may be missing; the reopen
	// itself is not affected.
	HistoryWarning string
	// Already is true when the proposal was already pending or stale.
	Already bool
	DryRun  bool
}

// liveRecordError refuses a reopen because the promoted record is still live.
// It wraps domain.ErrConflict.
type liveRecordError struct {
	proposalID string
	projectID  string
	record     PromoteRecord
}

func (e *liveRecordError) Error() string {
	return fmt.Sprintf("%v: proposal %s is promoted to %s %s, which is still live; "+
		"trash it first (brain record trash %s --project %s --yes), then reopen the proposal",
		domain.ErrConflict, e.proposalID, e.record.Kind, e.record.ID, e.record.ID, e.projectID)
}

func (e *liveRecordError) Unwrap() error { return domain.ErrConflict }

// ReopenProposal puts one promoted proposal back to pending when its record is
// not live. A pending or stale proposal is an idempotent success; a dismissed
// or an idea proposal is a conflict. A record absorbed by a merge or archived
// by consolidation is reopened too (the caller asked for this proposal by id);
// the result says so. The decision runs under the per-proposal lock on the
// proposal as re-read under it, so a reopen and a promotion of the same
// proposal cannot interleave.
func (a *App) ReopenProposal(ctx context.Context, opts ReopenOptions) (ReopenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ReopenResult{}, err
	}
	if a.deps.Proposals == nil {
		return ReopenResult{}, notImplemented("reopen: proposal store")
	}
	if a.deps.Store == nil {
		return ReopenResult{}, notImplemented("reopen: store")
	}
	proposalID := strings.TrimSpace(opts.ProposalID)
	if err := domain.ValidateProposalID("proposal.id", proposalID); err != nil {
		return ReopenResult{}, err
	}
	proposal, err := a.loadProposal(ctx, opts.ProjectID, proposalID)
	if err != nil {
		return ReopenResult{}, err
	}
	var result ReopenResult
	if opts.DryRun {
		result, err = a.reopenLocked(ctx, proposal, true)
	} else {
		_, err = a.withLockedProposal(ctx, proposal, func(current domain.Proposal) error {
			var err error
			result, err = a.reopenLocked(ctx, current, false)
			return err
		})
	}
	if err != nil || result.Record.ID == "" {
		return result, err
	}
	trail, trailErr := a.loadReopenTrail(ctx, result.Proposal.ProjectID, false)
	if trailErr != nil {
		result.HistoryWarning = fmt.Sprintf("the merge and consolidation history could not be read (%v); "+
			"whether record %s was merged or archived is unknown", trailErr, result.Record.ID)
		return result, nil
	}
	result.MergedInto = trail.trash[result.Record.ID].MergedInto
	result.ArchivedBy = trail.archived[result.Record.ID]
	return result, nil
}

// withLockedProposal runs fn on the proposal as re-read under its lock when
// the store offers one, otherwise on proposal as given. The outcome tells a
// lock failure and a failed re-read apart from an error of fn.
func (a *App) withLockedProposal(ctx context.Context, proposal domain.Proposal,
	fn func(current domain.Proposal) error) (promoteLockOutcome, error) {
	locker, locked := a.deps.Proposals.(ports.ProposalLocker)
	if !locked {
		return promoteLockRan, fn(proposal)
	}
	outcome := promoteLockNotEntered
	err := locker.WithProposalLock(ctx, proposal.ProjectID, proposal.ID, func(context.Context) error {
		current, err := a.deps.Proposals.Get(ctx, proposal.ProjectID, proposal.ID)
		if err != nil {
			outcome = promoteLockReadFailed
			return fmt.Errorf("load proposal %s: %w", proposal.ID, err)
		}
		outcome = promoteLockRan
		return fn(current)
	})
	return outcome, err
}

// reopenLocked decides and applies one reopen. Liveness is the scan promotion
// uses (findProposalRecord), so "live" means the same thing in both commands.
func (a *App) reopenLocked(ctx context.Context, proposal domain.Proposal, dryRun bool) (ReopenResult, error) {
	switch proposal.StatusOrPending() {
	case domain.ProposalPending, domain.ProposalStale:
		return ReopenResult{Proposal: proposal, Already: true, DryRun: dryRun}, nil
	case domain.ProposalDismissed:
		return ReopenResult{}, fmt.Errorf("%w: proposal %s is dismissed; a dismissal is not reopened",
			domain.ErrConflict, proposal.ID)
	}
	if proposal.Kind == domain.ProposalIdea {
		// An idea is found in the trash too (findPromotedIdea), and ideas are
		// not trashed through brain record trash: there is nothing to reopen.
		return ReopenResult{}, fmt.Errorf("%w: proposal %s is an idea proposal; only note, decision and attempt proposals are reopened",
			domain.ErrConflict, proposal.ID)
	}
	holder, found, err := a.findProposalRecord(ctx, proposal)
	if err != nil {
		return ReopenResult{}, err
	}
	if found {
		return ReopenResult{}, &liveRecordError{proposalID: proposal.ID, projectID: proposal.ProjectID, record: holder}
	}
	released := releasedRecord(proposal)
	if dryRun {
		return ReopenResult{Proposal: proposal, Record: released, DryRun: true}, nil
	}
	updated, err := a.applyReopen(ctx, proposal)
	if err != nil {
		return ReopenResult{}, err
	}
	return ReopenResult{Proposal: updated, Record: released}, nil
}

// releasedRecord is the promoted record a promoted proposal points to.
func releasedRecord(proposal domain.Proposal) PromoteRecord {
	return PromoteRecord{
		Kind:  proposalRecordKind(proposal.PromotedRecordID, proposal.Kind),
		ID:    proposal.PromotedRecordID,
		Title: proposal.Title,
	}
}

// liveProposalRecords lists the decisions, attempts and notes of a project
// once and maps every source.proposal_id to the first record holding it, in
// the order findPromotedRecord scans them.
func (a *App) liveProposalRecords(ctx context.Context, projectID string) (map[string]PromoteRecord, error) {
	live := map[string]PromoteRecord{}
	add := func(source *domain.SourceRef, record PromoteRecord) {
		if source == nil || source.ProposalID == "" {
			return
		}
		if _, seen := live[source.ProposalID]; !seen {
			live[source.ProposalID] = record
		}
	}
	decisions, err := a.listDecisions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, decision := range decisions {
		add(decision.Source, PromoteRecord{Kind: domain.ProposalDecision, ID: decision.ID, Title: decision.Title})
	}
	attempts, err := a.listAttempts(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, attempt := range attempts {
		add(attempt.Source, PromoteRecord{Kind: domain.ProposalAttempt, ID: attempt.ID, Title: attempt.Title})
	}
	notes, err := a.listNotes(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, note := range notes {
		add(note.Source, PromoteRecord{Kind: domain.ProposalNote, ID: note.ID, Title: note.Title})
	}
	return live, nil
}

// reopenTrail is what the store can tell about records that left the live
// records: the trash copies (with their merge marker) and the records an
// applied consolidation archived.
type reopenTrail struct {
	// trash maps a trashed record id to its trash entry; nil when the store
	// cannot list its trash.
	trash map[string]ports.TrashedRecord
	// archived maps an archived record id to its consolidation manifest.
	archived map[string]string
}

// loadReopenTrail lists the trash and the consolidation archives of a
// project. needTrash makes a store without a trash listing an error.
func (a *App) loadReopenTrail(ctx context.Context, projectID string, needTrash bool) (reopenTrail, error) {
	trail := reopenTrail{archived: map[string]string{}}
	if editor, ok := a.deps.Store.(ports.RecordEditor); ok {
		items, err := editor.ListTrash(ctx, projectID)
		if err != nil {
			return reopenTrail{}, fmt.Errorf("list trash: %w", err)
		}
		trail.trash = make(map[string]ports.TrashedRecord, len(items))
		for _, item := range items {
			trail.trash[item.ID] = item
		}
	} else if needTrash {
		return reopenTrail{}, fmt.Errorf("%w: this store cannot list its trash", domain.ErrUnsupported)
	}
	if lister, ok := a.deps.Store.(ports.ConsolidationArchiveLister); ok {
		archived, err := lister.ArchivedRecords(ctx, projectID)
		if err != nil {
			return reopenTrail{}, fmt.Errorf("list consolidation archives: %w", err)
		}
		trail.archived = archived
	}
	return trail, nil
}

// consolidated reports whether recordID left the live records through a merge
// (its trash copy names a survivor) or a consolidation archive.
func (t reopenTrail) consolidated(recordID string) bool {
	return t.trash[recordID].MergedInto != "" || t.archived[recordID] != ""
}

// BulkReopenOptions selects the promoted proposals of one connection to
// reopen.
type BulkReopenOptions struct {
	// ConnectionID is the source connection; required. Its provider must be
	// one of MemoryProviders, as for bulk promotion.
	ConnectionID string
	// ProjectID scopes the run; empty resolves the one project that holds
	// promoted proposals of the connection.
	ProjectID string
	// MemoryProviders are the providers whose sources emit memory items.
	MemoryProviders []string
	// Kind keeps only proposals of this kind (note, decision or attempt).
	Kind domain.ProposalKind
	// Limit reopens at most this many proposals; 0 means no limit.
	Limit int
	// TrashedSince, when set, reopens only proposals whose record has a trash
	// copy that the journal shows trashed at or after this instant.
	TrashedSince time.Time
	// Yes confirms the run; required unless DryRun is set.
	Yes bool
	// DryRun counts what a run would do and writes nothing (no lock file).
	DryRun bool
}

// BulkReopenResult is the summary of one bulk reopen. Selected counts the
// promoted note, decision and attempt proposals of the connection; each is
// reopened, skipped in one class, failed or remaining.
type BulkReopenResult struct {
	ProjectID    string
	ConnectionID string
	Selected     int
	// Reopened counts the proposals put back to pending (would be, in a dry
	// run).
	Reopened int
	// SkippedLive counts proposals whose record is live, also when it became
	// live (restored, or promoted again elsewhere) after the listing.
	SkippedLive int
	// SkippedConsolidated counts proposals whose record was absorbed by a
	// merge or archived by consolidation: content the owner curated away.
	SkippedConsolidated int
	// SkippedNotTrashedSince counts, with TrashedSince, proposals whose
	// record has no trash copy or was trashed before that instant.
	SkippedNotTrashedSince int
	// SkippedLocked counts proposals another writer changed between the
	// listing and their lock: no longer promoted, or promoted to another
	// record that is not live.
	SkippedLocked int
	// SkippedGone counts proposals deleted between the listing and their lock.
	SkippedGone int
	Failed      int
	Remaining   int
	DryRun      bool
	Interrupted bool
	// ProposalIDs are the proposals this run reopened (would reopen, in a dry
	// run), in order; RecordIDs are their old record ids, index by index.
	ProposalIDs []string
	RecordIDs   []string
	Failures    []BulkFailure
}

// BulkReopen reopens the promoted proposals of one memory connection whose
// records are no longer live, in proposal id order. Records absorbed by a
// merge (marker on the trash copy) or archived by an applied consolidation
// manifest of this data directory are not reopened in bulk. The live records
// of the project are listed once per run; under each proposal's lock the one
// record it points to is read again, so a record restored or re-promoted
// after the listing is never reopened while live.
func (a *App) BulkReopen(ctx context.Context, opts BulkReopenOptions) (BulkReopenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := a.checkBulkReopen(opts); err != nil {
		return BulkReopenResult{}, err
	}
	setup := context.WithoutCancel(ctx)
	connection, err := a.bulkConnection(setup, strings.TrimSpace(opts.ConnectionID), opts.MemoryProviders)
	if err != nil {
		return BulkReopenResult{}, err
	}
	selectFn := func(ctx context.Context, projectID, connectionID string) ([]domain.Proposal, error) {
		return a.bulkReopenSelect(ctx, projectID, connectionID, opts.Kind)
	}
	projectID, err := a.bulkProject(setup, opts.ProjectID, connection, selectFn, "promoted")
	if err != nil {
		return BulkReopenResult{}, err
	}
	result := BulkReopenResult{ProjectID: projectID, ConnectionID: connection.ID, DryRun: opts.DryRun}
	if projectID == "" {
		return result, nil
	}
	selected, err := selectFn(setup, projectID, connection.ID)
	if err != nil {
		return BulkReopenResult{}, err
	}
	result.Selected = len(selected)
	if len(selected) == 0 {
		return result, nil
	}
	run := &bulkReopenRun{app: a, opts: opts, result: &result}
	if run.live, err = a.liveProposalRecords(setup, projectID); err != nil {
		return BulkReopenResult{}, fmt.Errorf("list live records: %w", err)
	}
	if run.trail, err = a.loadReopenTrail(setup, projectID, !opts.TrashedSince.IsZero()); err != nil {
		// Without the history a curated-away record looks like ordinary trash.
		return BulkReopenResult{}, fmt.Errorf("%w; nothing was reopened: fix or remove that file, "+
			"or reopen single proposals by id (brain promote <proposal-id> --reopen --project %s)", err, projectID)
	}
	if !opts.TrashedSince.IsZero() {
		if run.trashedSince, err = a.trashedSince(setup, projectID, opts.TrashedSince); err != nil {
			return BulkReopenResult{}, err
		}
	}
	processed := 0
	for _, proposal := range selected {
		if opts.Limit > 0 && result.Reopened >= opts.Limit {
			break
		}
		if ctx.Err() != nil || !run.one(ctx, proposal) {
			result.Interrupted = true
			break
		}
		processed++
	}
	result.Remaining = len(selected) - processed
	return result, nil
}

// trashedSince returns the ids of the records the journal shows trashed in
// projectID at or after since. The journal is the only trashed-at time the
// engine keeps (the trash copy itself carries none). It pages backward: while
// a page is full, the next page ends (inclusively) at the oldest time of the
// previous one, so entries sharing a boundary timestamp are read again rather
// than lost. A full page that does not reach further back (every entry has
// one timestamp, or the journal ignores Until) is refused rather than
// reopening fewer records silently.
func (a *App) trashedSince(ctx context.Context, projectID string, since time.Time) (map[string]bool, error) {
	if a.deps.Journal == nil {
		return nil, domain.NewValidationError("trashed-since", "this store keeps no journal, so trash times are unknown")
	}
	ids := map[string]bool{}
	var until time.Time
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := a.deps.Journal.Read(ctx, ports.JournalQuery{
			Project: projectID, Event: JournalTrash, Since: since, Until: until, Limit: trashedSincePage,
		})
		if err != nil {
			return nil, fmt.Errorf("read the journal for trash times: %w", err)
		}
		oldest := time.Time{}
		for _, entry := range entries {
			if entry.Time.Before(since) || (!until.IsZero() && entry.Time.After(until)) {
				continue
			}
			ids[entry.ID] = true
			if oldest.IsZero() || entry.Time.Before(oldest) {
				oldest = entry.Time
			}
		}
		if len(entries) < trashedSincePage {
			return ids, nil
		}
		if oldest.IsZero() || (!until.IsZero() && !oldest.Before(until)) {
			return nil, fmt.Errorf("%w: the journal returned %d trash events that do not reach back past %s; "+
				"trash times since %s cannot be read completely", domain.ErrConflict, len(entries),
				until.UTC().Format(time.RFC3339Nano), since.UTC().Format(time.RFC3339))
		}
		until = oldest
	}
}

// trashedSincePage is the page size of the backward journal read: the
// largest page every journal returns in full (ports.JournalMaxLimit).
const trashedSincePage = ports.JournalMaxLimit

// checkBulkReopen validates the options and the dependencies.
func (a *App) checkBulkReopen(opts BulkReopenOptions) error {
	if a.deps.Proposals == nil {
		return notImplemented("reopen: proposal store")
	}
	if a.deps.Store == nil {
		return notImplemented("reopen: store")
	}
	if a.deps.Connections == nil {
		return notImplemented("reopen: connection catalogue")
	}
	if strings.TrimSpace(opts.ConnectionID) == "" {
		return domain.NewValidationError("source", "a connection id is required")
	}
	switch opts.Kind {
	case "", domain.ProposalNote, domain.ProposalDecision, domain.ProposalAttempt:
	default:
		return domain.NewValidationError("kind", fmt.Sprintf("unknown kind %q (use note, decision or attempt)", opts.Kind))
	}
	if opts.Limit < 0 {
		return domain.NewValidationError("limit", "must not be negative")
	}
	if !opts.DryRun && !opts.Yes {
		return domain.NewValidationError("yes", "bulk reopen needs --yes (or --dry-run to preview)")
	}
	return nil
}

// bulkReopenSelect lists the promoted note, decision and attempt proposals of
// one connection (of kind when set), ordered by proposal id.
func (a *App) bulkReopenSelect(ctx context.Context, projectID, connectionID string, kind domain.ProposalKind) ([]domain.Proposal, error) {
	proposals, err := a.deps.Proposals.List(ctx, projectID, ports.ProposalListOptions{
		Statuses:     []domain.ProposalStatus{domain.ProposalPromoted},
		ConnectionID: connectionID,
		Kind:         kind,
	})
	if err != nil {
		return nil, fmt.Errorf("list proposals: %w", err)
	}
	kept := proposals[:0]
	for _, proposal := range proposals {
		if proposal.Kind != domain.ProposalIdea {
			kept = append(kept, proposal)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].ID < kept[j].ID })
	return kept, nil
}

// bulkReopenRun is the state of one bulk reopen.
type bulkReopenRun struct {
	app    *App
	opts   BulkReopenOptions
	result *BulkReopenResult
	// live is the live-record index (source.proposal_id -> record) built
	// once before the loop.
	live map[string]PromoteRecord
	// trail is the trash and archive view built once before the loop.
	trail reopenTrail
	// trashedSince holds the records trashed at or after opts.TrashedSince;
	// nil without the flag.
	trashedSince map[string]bool
}

// reopenSkip is the class a candidate is skipped in, or "" to reopen it.
type reopenSkip string

const (
	reopenSkipNone         reopenSkip = ""
	reopenSkipLive         reopenSkip = "live"
	reopenSkipConsolidated reopenSkip = "consolidated"
	reopenSkipNotSince     reopenSkip = "not_trashed_since"
	reopenSkipLocked       reopenSkip = "locked"
	reopenSkipGone         reopenSkip = "gone"
)

// classify applies the bulk rules, first match wins: a live record (by the
// index), a record curated away by a merge or consolidation, then the
// --trashed-since window.
func (r *bulkReopenRun) classify(proposal domain.Proposal) reopenSkip {
	recordID := proposal.PromotedRecordID
	switch {
	case r.live[proposal.ID].ID != "":
		return reopenSkipLive
	case r.trail.consolidated(recordID):
		return reopenSkipConsolidated
	case r.trashedSince != nil && (r.trail.trash[recordID].ID == "" || !r.trashedSince[recordID]):
		return reopenSkipNotSince
	}
	return reopenSkipNone
}

// one processes one selected proposal. It returns false when the context was
// cancelled while it ran: the proposal is then not counted. Under the lock it
// re-reads the proposal and checks only the one record it points to: a
// different promoted record id means another writer acted meanwhile, and a
// live record (a restore keeps the id) is skipped. No listing of the project
// happens per proposal.
func (r *bulkReopenRun) one(ctx context.Context, proposal domain.Proposal) bool {
	if r.opts.DryRun {
		if skip := r.classify(proposal); skip != reopenSkipNone {
			r.skip(skip)
			return true
		}
		r.reopened(proposal.ID, proposal.PromotedRecordID)
		return true
	}
	skip := reopenSkipNone
	outcome, err := r.app.withLockedProposal(ctx, proposal, func(current domain.Proposal) error {
		var err error
		skip, err = r.decideLocked(ctx, proposal, current)
		if err != nil || skip != reopenSkipNone {
			return err
		}
		_, err = r.app.applyReopen(ctx, current)
		return err
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return false
	case outcome == promoteLockReadFailed && errors.Is(err, domain.ErrNotFound):
		r.skip(reopenSkipGone)
	case err != nil:
		r.result.Failed++
		r.result.Failures = append(r.result.Failures, BulkFailure{ID: proposal.ID,
			Reason: bulkFailureReason(err, PromoteResult{}, outcome)})
	case skip != reopenSkipNone:
		r.skip(skip)
	default:
		r.reopened(proposal.ID, proposal.PromotedRecordID)
	}
	return true
}

// decideLocked classifies the proposal as re-read under its lock against the
// one listed. It reads at most one record.
func (r *bulkReopenRun) decideLocked(ctx context.Context, listed, current domain.Proposal) (reopenSkip, error) {
	if current.StatusOrPending() != domain.ProposalPromoted {
		return reopenSkipLocked, nil
	}
	if current.PromotedRecordID != listed.PromotedRecordID {
		// Another writer reopened and promoted it again meanwhile.
		live, err := r.app.recordLive(ctx, current)
		if err != nil {
			return reopenSkipNone, err
		}
		if live {
			return reopenSkipLive, nil
		}
		return reopenSkipLocked, nil
	}
	if skip := r.classify(current); skip != reopenSkipNone {
		return skip, nil
	}
	live, err := r.app.recordLive(ctx, current)
	if err != nil {
		return reopenSkipNone, err
	}
	if live {
		return reopenSkipLive, nil
	}
	return reopenSkipNone, nil
}

// recordLive reports whether the record a promoted proposal points to is
// live, by one read when the store can look a record up by id, otherwise by
// the scan promotion uses.
func (a *App) recordLive(ctx context.Context, proposal domain.Proposal) (bool, error) {
	if locator, ok := a.deps.Store.(ports.RecordLocator); ok {
		kind := string(proposalRecordKind(proposal.PromotedRecordID, proposal.Kind))
		return locator.RecordLive(ctx, proposal.ProjectID, kind, proposal.PromotedRecordID)
	}
	_, found, err := a.findProposalRecord(ctx, proposal)
	return found, err
}

// applyReopen writes the reopen of a promoted proposal the caller has
// checked under its lock.
func (a *App) applyReopen(ctx context.Context, proposal domain.Proposal) (domain.Proposal, error) {
	reopener, ok := a.deps.Proposals.(ports.ProposalReopener)
	if !ok {
		return domain.Proposal{}, fmt.Errorf("%w: reopening proposals is not supported by this store", domain.ErrUnsupported)
	}
	updated, err := reopener.ReopenProposal(ctx, proposal.ProjectID, proposal.ID, proposal.PromotedRecordID)
	if err != nil {
		return domain.Proposal{}, fmt.Errorf("reopen proposal %s: %w", proposal.ID, err)
	}
	return updated, nil
}

func (r *bulkReopenRun) reopened(proposalID, recordID string) {
	r.result.Reopened++
	r.result.ProposalIDs = append(r.result.ProposalIDs, proposalID)
	r.result.RecordIDs = append(r.result.RecordIDs, recordID)
}

func (r *bulkReopenRun) skip(class reopenSkip) {
	switch class {
	case reopenSkipLive:
		r.result.SkippedLive++
	case reopenSkipConsolidated:
		r.result.SkippedConsolidated++
	case reopenSkipNotSince:
		r.result.SkippedNotTrashedSince++
	case reopenSkipLocked:
		r.result.SkippedLocked++
	case reopenSkipGone:
		r.result.SkippedGone++
	}
}
