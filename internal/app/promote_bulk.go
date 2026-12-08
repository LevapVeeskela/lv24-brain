package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Bulk promotion (spec S8 WP2): every pending proposal of one connection in
// one project goes through the same core as `brain promote <id>`
// (promoteUnderLock and promoteLocked), one proposal at a time, in proposal id
// order. Only memory connections qualify, and only proposals of the memory
// rule are promoted, so every record keeps the provenance and the quarantine
// of an imported memory: reviewed: false until `brain record review`.

// BulkPromoteOptions selects the proposals of one connection to promote.
type BulkPromoteOptions struct {
	// ConnectionID is the source connection; required. Its provider must be
	// one of MemoryProviders.
	ConnectionID string
	// ProjectID scopes the run; empty resolves the one project that holds
	// pending proposals of the connection (ambiguity is a validation error).
	ProjectID string
	// MemoryProviders are the providers whose sources emit memory items. The
	// composition root takes them from the connector registry
	// (connectorbuild.Registry.ProvidersEmitting(domain.ItemMemory)); an
	// empty list refuses every connection.
	MemoryProviders []string
	// Kind keeps only proposals of this kind (note, decision or attempt).
	Kind domain.ProposalKind
	// MinConfidence skips proposals whose confidence is below it; 0 keeps all.
	MinConfidence float64
	// Limit promotes at most this many proposals; 0 means no limit.
	Limit int
	// IncludeNearDuplicates also promotes proposals marked near_duplicate_of.
	IncludeNearDuplicates bool
	// AllowProtected lets the run write into a protected project; it is
	// passed to every promotion.
	AllowProtected bool
	// Yes confirms the run, including a local-only source. It is required
	// unless DryRun is set.
	Yes bool
	// DryRun counts what a run would do and writes nothing at all: no record,
	// no proposal status, no lock file.
	DryRun bool
	// DismissDuplicates dismisses, under the same per-proposal lock, every
	// proposal whose promotion is refused as an exact duplicate of a live
	// record, with the reason "duplicate of <kind> <record id>" on the
	// proposal, and every proposal whose memory a live record of another
	// project already carries, with the reason "imported elsewhere". A rerun finds them dismissed and leaves them alone. The
	// proposal store must implement ports.ProposalDismisser.
	DismissDuplicates bool
}

// Failure reason classes of a bulk run. They are content-free: they never
// carry proposal or record text.
const (
	// BulkFailLock: the proposal lock could not be taken (another writer held
	// it past the timeout).
	BulkFailLock = "lock"
	// BulkFailRead: the proposal could not be re-read under its lock for a
	// reason other than being gone.
	BulkFailRead       = "read"
	BulkFailProtected  = "protected"
	BulkFailLimit      = "limit"
	BulkFailValidation = "validation"
	BulkFailConflict   = "conflict"
	// BulkFailStatus: the record was written but the proposal could not be
	// marked promoted; a rerun repairs it.
	BulkFailStatus = "status"
	// BulkFailWrite: any other error of the write. The record may exist with
	// a later step (index, journal) failed; a rerun finds it by its proposal
	// id and repairs the proposal status instead of writing it again.
	BulkFailWrite = "write"
	// BulkFailDismiss: the promotion was refused as a duplicate and
	// --dismiss-duplicates could not dismiss the proposal; a rerun retries.
	BulkFailDismiss = "dismiss"
)

// BulkFailure names one proposal (bulk promotion) or record (bulk review)
// that failed, and the content-free reason class.
type BulkFailure struct {
	ID     string
	Reason string
}

// BulkPromoteResult is the summary of one bulk run. Selected counts the pending
// and stale proposals of the connection; every one of them is either promoted,
// skipped in one class, failed, or remaining (not reached because of the limit
// or an interruption).
type BulkPromoteResult struct {
	ProjectID            string
	ConnectionID         string
	Selected             int
	Promoted             int
	SkippedStale         int
	SkippedSnoozed       int
	SkippedNearDuplicate int
	SkippedDuplicate     int
	SkippedLowConfidence int
	SkippedKind          int
	// SkippedRule counts proposals made by a digest rule other than the
	// memory rule; bulk promotion never promotes them.
	SkippedRule int
	// SkippedLocked counts proposals another writer promoted or dismissed
	// while this run waited for their lock.
	SkippedLocked int
	// SkippedGone counts proposals deleted between the listing and their
	// lock.
	SkippedGone int
	// SkippedImportedElsewhere counts proposals whose memory a live record of
	// another project already carries (ErrImportedElsewhere); they are never
	// promoted by a bulk run.
	SkippedImportedElsewhere int
	// DismissedDuplicates counts the SkippedDuplicate proposals this run
	// dismissed (DismissDuplicates); a dry run counts the ones it would
	// dismiss. It is a subset of SkippedDuplicate, not a class of its own.
	DismissedDuplicates int
	// DismissedImportedElsewhere counts the SkippedImportedElsewhere
	// proposals this run dismissed (DismissDuplicates), or a dry run would.
	DismissedImportedElsewhere int
	Failed                     int
	Remaining                  int
	DryRun                     bool
	// Interrupted is true when the context was cancelled before the run
	// reached every selected proposal.
	Interrupted bool
	// RecordIDs are the records this run created (or repaired), in order.
	// A dry run creates none.
	RecordIDs []string
	Failures  []BulkFailure
}

// bulkSkip is the class a proposal is skipped in, or "" to promote it.
type bulkSkip string

const (
	bulkSkipNone          bulkSkip = ""
	bulkSkipRule          bulkSkip = "rule"
	bulkSkipKind          bulkSkip = "kind"
	bulkSkipLowConfidence bulkSkip = "low_confidence"
	bulkSkipSnoozed       bulkSkip = "snoozed"
	bulkSkipStale         bulkSkip = "stale"
	bulkSkipNear          bulkSkip = "near_duplicate"
	bulkSkipDuplicate     bulkSkip = "duplicate"
	bulkSkipLocked        bulkSkip = "locked"
	bulkSkipGone          bulkSkip = "gone"
	bulkSkipElsewhere     bulkSkip = "imported_elsewhere"
)

// BulkPromote promotes the pending proposals of one memory connection. It
// never stops on one proposal's failure; it stops between proposals when ctx
// is cancelled and reports what it did.
func (a *App) BulkPromote(ctx context.Context, opts BulkPromoteOptions) (BulkPromoteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := a.checkBulkPromote(opts); err != nil {
		return BulkPromoteResult{}, err
	}
	// The setup reads are short and write nothing; a cancel is honoured
	// between proposals, so an interrupted run always reports its summary.
	setup := context.WithoutCancel(ctx)
	connection, err := a.bulkConnection(setup, strings.TrimSpace(opts.ConnectionID), opts.MemoryProviders)
	if err != nil {
		return BulkPromoteResult{}, err
	}
	projectID, err := a.bulkProject(setup, opts.ProjectID, connection, a.bulkSelect, "pending")
	if err != nil {
		return BulkPromoteResult{}, err
	}
	result := BulkPromoteResult{ProjectID: projectID, ConnectionID: connection.ID, DryRun: opts.DryRun}
	if projectID == "" {
		return result, nil
	}
	if !opts.AllowProtected {
		// Refuse a protected project once, before any lock or scan, instead
		// of failing every proposal of it.
		if err := a.checkWriteProtection(projectID, "", false); err != nil {
			return BulkPromoteResult{}, err
		}
	}
	selected, err := a.bulkSelect(setup, projectID, connection.ID)
	if err != nil {
		return BulkPromoteResult{}, err
	}
	result.Selected = len(selected)
	if len(selected) > 0 {
		// Every promotion checks the identity map; its readiness is checked
		// once per run, before the first lock.
		if err := a.checkIdentityMap(setup); err != nil {
			return BulkPromoteResult{}, err
		}
	}
	run := &bulkRun{app: a, opts: opts, result: &result, connection: connection,
		records:    newPromotedRecordIndex(projectID),
		candidates: newWriteCandidateIndex(projectID)}
	if opts.DryRun {
		if run.seen, err = a.bulkDedupSeen(setup, projectID); err != nil {
			return BulkPromoteResult{}, err
		}
	}
	processed := 0
	for _, proposal := range selected {
		if opts.Limit > 0 && result.Promoted >= opts.Limit {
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

// checkBulkPromote validates the options and the dependencies.
func (a *App) checkBulkPromote(opts BulkPromoteOptions) error {
	if a.deps.Proposals == nil {
		return notImplemented("promote: proposal store")
	}
	if a.deps.Store == nil {
		return notImplemented("promote: store")
	}
	if a.deps.Connections == nil {
		return notImplemented("promote: connection catalogue")
	}
	if strings.TrimSpace(opts.ConnectionID) == "" {
		return domain.NewValidationError("source", "a connection id is required")
	}
	switch opts.Kind {
	case "", domain.ProposalNote, domain.ProposalDecision, domain.ProposalAttempt:
	default:
		return domain.NewValidationError("kind", fmt.Sprintf("unknown kind %q (use note, decision or attempt)", opts.Kind))
	}
	if opts.MinConfidence < 0 || opts.MinConfidence > 1 || math.IsNaN(opts.MinConfidence) {
		return domain.NewValidationError("min-confidence", "must be between 0 and 1")
	}
	if opts.Limit < 0 {
		return domain.NewValidationError("limit", "must not be negative")
	}
	if !opts.DryRun && !opts.Yes {
		return domain.NewValidationError("yes", "bulk promotion needs --yes (or --dry-run to preview)")
	}
	if _, ok := a.deps.Proposals.(ports.ProposalDismisser); opts.DismissDuplicates && !ok {
		return domain.NewValidationError("dismiss-duplicates", "this proposal store cannot dismiss proposals with a reason")
	}
	return nil
}

// bulkConnection loads the connection of a run and refuses one that is
// unknown or does not read a memory store: only memory proposals keep the
// import quarantine that bulk promotion relies on.
func (a *App) bulkConnection(ctx context.Context, connectionID string, memoryProviders []string) (domain.Connection, error) {
	connection, err := a.deps.Connections.Get(ctx, connectionID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Connection{}, domain.NewValidationError("source", fmt.Sprintf("unknown connection %q", connectionID))
	}
	if err != nil {
		return domain.Connection{}, fmt.Errorf("load connection: %w", err)
	}
	if !slices.Contains(memoryProviders, connection.Provider) {
		return domain.Connection{}, domain.NewValidationError("source", fmt.Sprintf(
			"connection %q (provider %s) does not read a memory store; bulk promotion covers memory connections only",
			connection.ID, connection.Provider))
	}
	return connection, nil
}

// bulkSelector lists the proposals of one connection in one project that a
// bulk run works on.
type bulkSelector func(ctx context.Context, projectID, connectionID string) ([]domain.Proposal, error)

// bulkProject resolves the project of a bulk run. An explicit project is
// resolved like the single path does. Without one, the registered projects
// are scanned with selectFn for proposals of the connection (pending ones for
// bulk promotion, promoted ones for bulk reopen; noun names them in the
// ambiguity error): one project is the answer, several are ambiguous. With
// none, the connection's only mapped project is used, or "" (nothing to do).
func (a *App) bulkProject(ctx context.Context, projectID string, connection domain.Connection,
	selectFn bulkSelector, noun string) (string, error) {
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		project, err := a.ensureProject(ctx, projectID, false)
		if err != nil {
			return "", err
		}
		return project.ID, nil
	}
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return "", err
	}
	var holders []string
	for _, project := range projects {
		held, err := selectFn(ctx, project.ID, connection.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if len(held) > 0 {
			holders = append(holders, project.ID)
		}
	}
	switch {
	case len(holders) == 1:
		return holders[0], nil
	case len(holders) > 1:
		return "", domain.NewValidationError("project", fmt.Sprintf(
			"connection %q has %s proposals in %d projects; pass --project", connection.ID, noun, len(holders)))
	case len(connection.Projects) == 1:
		project, err := a.ensureProject(ctx, connection.Projects[0], false)
		if err != nil {
			return "", err
		}
		return project.ID, nil
	}
	return "", nil
}

// bulkSelect lists the pending and stale proposals of one connection in one
// project, ordered by proposal id so a run is deterministic and resumable.
func (a *App) bulkSelect(ctx context.Context, projectID, connectionID string) ([]domain.Proposal, error) {
	proposals, err := a.deps.Proposals.List(ctx, projectID, ports.ProposalListOptions{
		Statuses:     []domain.ProposalStatus{domain.ProposalPending, domain.ProposalStale},
		ConnectionID: connectionID,
	})
	if err != nil {
		return nil, fmt.Errorf("list proposals: %w", err)
	}
	sort.Slice(proposals, func(i, j int) bool { return proposals[i].ID < proposals[j].ID })
	return proposals, nil
}

// bulkDedupSeen loads the fingerprints of the current notes, decisions and
// attempts of the project, per kind, the way the write-time duplicate check
// sees them. Only the dry run needs it: a real run relies on that check.
func (a *App) bulkDedupSeen(ctx context.Context, projectID string) (map[string]map[string]bool, error) {
	in, err := a.duplicateInputs(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("load curated records for dedup: %w", err)
	}
	seen := map[string]map[string]bool{}
	add := func(kind string, candidates []duplicateCandidate) {
		set := map[string]bool{}
		for _, candidate := range candidates {
			set[candidate.hash] = true
		}
		seen[kind] = set
	}
	add(ports.RecordNote, noteDuplicateCandidates(in.notes))
	add(ports.RecordDecision, decisionDuplicateCandidates(in.decisions))
	add(ports.RecordAttempt, attemptDuplicateCandidates(in.attempts))
	return seen, nil
}

// bulkRun is the state of one bulk run.
type bulkRun struct {
	app    *App
	opts   BulkPromoteOptions
	result *BulkPromoteResult
	// connection is the run's connection, loaded once and reused by every
	// source-health check.
	connection domain.Connection
	// seen holds, for a dry run only, the fingerprints the write-time
	// duplicate check would compare per kind, including the records the run
	// itself would have written so far.
	seen map[string]map[string]bool
	// records is the run's promoted-record index of the project: the
	// record-first lookup of every proposal reads it instead of listing every
	// decision, attempt and note again, and a real run adds each record it
	// writes. A dry run writes nothing, so its index stays the store's view.
	// A record another process writes during the run without marking its
	// proposal (a crashed `brain promote`) is not in the index; the record
	// write's own same-source retry and exact-duplicate checks still stop a
	// second copy of the same text, and a rerun repairs the status.
	records *promotedRecordIndex
	// candidates is the run's per-kind write candidate index (exact duplicate
	// hashes, relation sketches, and retry records), kept current as records
	// are written so the write path lists each kind at most once per run.
	candidates *writeCandidateIndex
}

// one processes one proposal. It returns false when the context was cancelled
// while the proposal was being processed: the proposal is then not counted and
// the run stops (a rerun picks it up; record-first repair keeps it single).
func (r *bulkRun) one(ctx context.Context, proposal domain.Proposal) bool {
	if r.opts.DryRun {
		return r.dryRun(ctx, proposal)
	}
	return r.promote(ctx, proposal)
}

// classify applies the selection rules to one proposal in a fixed order; the
// first match wins: rule, kind, confidence, snooze, stale (or orphaned)
// source, near duplicate. A real run applies it to the proposal as re-read
// under its lock. The source health it computed is returned for the write.
func (r *bulkRun) classify(ctx context.Context, proposal domain.Proposal) (bulkSkip, *proposalSourceHealth, error) {
	switch {
	case proposal.Rule != ProposalRuleMemory:
		return bulkSkipRule, nil, nil
	case r.opts.Kind != "" && proposal.Kind != r.opts.Kind:
		return bulkSkipKind, nil, nil
	case proposal.Confidence < r.opts.MinConfidence:
		return bulkSkipLowConfidence, nil, nil
	case proposal.IsSnoozed(r.app.now()):
		return bulkSkipSnoozed, nil, nil
	}
	health, err := r.app.proposalSourceHealthWith(ctx, proposal, &r.connection)
	if err != nil {
		return bulkSkipNone, nil, err
	}
	if health.Stale || health.Orphan {
		return bulkSkipStale, nil, nil
	}
	if proposal.NearDuplicateOf != "" && !r.opts.IncludeNearDuplicates {
		return bulkSkipNear, nil, nil
	}
	return bulkSkipNone, &health, nil
}

// promoteOptions is the single-promotion request every bulk promotion makes:
// default kind, title and decision status, no force, no duplicate override.
func (r *bulkRun) promoteOptions(proposal domain.Proposal) PromoteOptions {
	return PromoteOptions{
		ProposalID:     proposal.ID,
		ProjectID:      proposal.ProjectID,
		Yes:            true,
		AllowProtected: r.opts.AllowProtected,
		identityReady:  true,
	}
}

// promote runs the shared core under the per-proposal lock. Every skip rule
// is decided on the proposal as re-read under the lock, so a proposal
// finished, snoozed, marked or gone stale after the listing is skipped.
func (r *bulkRun) promote(ctx context.Context, proposal domain.Proposal) bool {
	skip := bulkSkipNone
	var admitErr error
	admit := func(current domain.Proposal) (*proposalSourceHealth, bool) {
		if current.StatusOrPending().Terminal() {
			skip = bulkSkipLocked
			return nil, false
		}
		class, health, err := r.classify(ctx, current)
		if err != nil {
			admitErr = err
			return nil, false
		}
		if class != bulkSkipNone {
			skip = class
			return nil, false
		}
		return health, true
	}
	dismissed, dismissErr := false, error(nil)
	var onDuplicate promoteDuplicateHook
	if r.opts.DismissDuplicates {
		onDuplicate = func(current domain.Proposal, dup error) error {
			dismissErr = r.dismissDuplicate(ctx, current, dup)
			dismissed = dismissErr == nil
			return dismissErr
		}
	}
	promoted, outcome, err := r.app.promoteUnderLock(ctx, r.promoteOptions(proposal), proposal, admit, r.records, r.candidates, onDuplicate)
	switch {
	case (err != nil || admitErr != nil) && ctx.Err() != nil:
		// Not counted: a record written before the cancel is found by the
		// record-first repair of the next run, which then counts it.
		return false
	case outcome == promoteLockReadFailed && errors.Is(err, domain.ErrNotFound):
		r.skip(bulkSkipGone)
	case admitErr != nil:
		r.fail(proposal.ID, bulkFailureReason(admitErr, PromoteResult{}, promoteLockRan))
	case outcome == promoteLockDeclined:
		r.skip(skip)
	case dismissErr != nil:
		r.fail(proposal.ID, BulkFailDismiss)
	case err != nil && errors.Is(err, ErrImportedElsewhere):
		r.skip(bulkSkipElsewhere)
		if dismissed {
			r.result.DismissedImportedElsewhere++
		}
	case err != nil && errors.Is(err, domain.ErrDuplicate):
		r.skip(bulkSkipDuplicate)
		if dismissed {
			r.result.DismissedDuplicates++
		}
	case err != nil:
		r.fail(proposal.ID, bulkFailureReason(err, promoted, outcome))
	default:
		r.result.Promoted++
		r.result.RecordIDs = append(r.result.RecordIDs, promoted.Record.ID)
	}
	return true
}

// dryRun previews one promotion without any write: the same skip rules, the
// same target validation, the record-first repair, the write-time refusals
// (protection, record validation, size caps) and the exact-duplicate refusal,
// predicted from the fingerprints of the current records plus the records the
// run would have written so far. It returns false when ctx was cancelled.
func (r *bulkRun) dryRun(ctx context.Context, proposal domain.Proposal) bool {
	class, _, err := r.classify(ctx, proposal)
	switch {
	case err != nil && ctx.Err() != nil:
		return false
	case err != nil:
		r.fail(proposal.ID, bulkFailureReason(err, PromoteResult{}, promoteLockRan))
		return true
	case class != bulkSkipNone:
		r.skip(class)
		return true
	}
	opts := r.promoteOptions(proposal)
	kind, status, err := promoteTarget(proposal, opts)
	if err != nil {
		r.fail(proposal.ID, bulkFailureReason(err, PromoteResult{}, promoteLockRan))
		return true
	}
	_, found, err := r.app.findProposalRecordIn(ctx, proposal, r.records)
	switch {
	case err != nil && ctx.Err() != nil:
		return false
	case err != nil:
		r.fail(proposal.ID, bulkFailureReason(err, PromoteResult{}, promoteLockRan))
		return true
	case found:
		// A real run repairs the status of an already written record.
		r.result.Promoted++
		return true
	}
	if strings.TrimSpace(proposal.ExternalID) != "" {
		live, err := r.app.liveIdentity(ctx, proposal.ProjectID, identityForms(proposal.ExternalID))
		switch {
		case err != nil && ctx.Err() != nil:
			return false
		case err != nil:
			r.fail(proposal.ID, bulkFailureReason(err, PromoteResult{}, promoteLockRan))
			return true
		case live == identityLiveElsewhere:
			r.skip(bulkSkipElsewhere)
			if r.opts.DismissDuplicates {
				r.result.DismissedImportedElsewhere++
			}
			return true
		}
	}
	write := promoteWriteFor(proposal, kind, status, proposal.Title, opts)
	if err := r.app.checkPromoteWrite(proposal.ProjectID, write); err != nil {
		r.fail(proposal.ID, bulkFailureReason(err, PromoteResult{}, promoteLockRan))
		return true
	}
	if recordKind, fingerprint, ok := write.dedupKey(); ok {
		if r.seen[recordKind][fingerprint] {
			r.skip(bulkSkipDuplicate)
			if r.opts.DismissDuplicates {
				r.result.DismissedDuplicates++
			}
			return true
		}
		r.seen[recordKind][fingerprint] = true
	}
	r.result.Promoted++
	return true
}

// dismissDuplicate dismisses one proposal whose promotion was refused as an
// exact duplicate; it runs under the proposal's lock. The reason names the
// record that already holds the text (kind and id only, never text).
func (r *bulkRun) dismissDuplicate(ctx context.Context, current domain.Proposal, dup error) error {
	dismisser, ok := r.app.deps.Proposals.(ports.ProposalDismisser)
	if !ok {
		return notImplemented("promote: dismiss a proposal with a reason")
	}
	_, err := dismisser.DismissProposal(ctx, current.ProjectID, current.ID, duplicateDismissReason(dup))
	return err
}

// importedElsewhereReason is the dismissal reason of a proposal whose memory
// a live record of another project carries. It names no project or record.
const importedElsewhereReason = "imported elsewhere"

// duplicateDismissReason is the reason --dismiss-duplicates stores on the
// proposal: "duplicate of <kind> <record id>", or "duplicate of an existing
// record" when the refusal does not name the record.
func duplicateDismissReason(dup error) string {
	if errors.Is(dup, ErrImportedElsewhere) {
		return importedElsewhereReason
	}
	var named *domain.DuplicateError
	if errors.As(dup, &named) && named.ID != "" {
		return "duplicate of " + named.Kind + " " + named.ID
	}
	return "duplicate of an existing record"
}

func (r *bulkRun) skip(class bulkSkip) {
	switch class {
	case bulkSkipRule:
		r.result.SkippedRule++
	case bulkSkipKind:
		r.result.SkippedKind++
	case bulkSkipLowConfidence:
		r.result.SkippedLowConfidence++
	case bulkSkipSnoozed:
		r.result.SkippedSnoozed++
	case bulkSkipStale:
		r.result.SkippedStale++
	case bulkSkipNear:
		r.result.SkippedNearDuplicate++
	case bulkSkipDuplicate:
		r.result.SkippedDuplicate++
	case bulkSkipLocked:
		r.result.SkippedLocked++
	case bulkSkipGone:
		r.result.SkippedGone++
	case bulkSkipElsewhere:
		r.result.SkippedImportedElsewhere++
	}
}

func (r *bulkRun) fail(proposalID, reason string) {
	r.result.Failed++
	r.result.Failures = append(r.result.Failures, BulkFailure{ID: proposalID, Reason: reason})
}

// bulkFailureReason maps a promotion error to a content-free class.
func bulkFailureReason(err error, result PromoteResult, outcome promoteLockOutcome) string {
	var protected *domain.ProtectedError
	var limit *domain.LimitError
	switch {
	case outcome == promoteLockNotEntered:
		return BulkFailLock
	case outcome == promoteLockReadFailed:
		return BulkFailRead
	case result.Record.ID != "":
		return BulkFailStatus
	case errors.As(err, &protected):
		return BulkFailProtected
	case errors.As(err, &limit):
		return BulkFailLimit
	case errors.Is(err, domain.ErrValidation):
		return BulkFailValidation
	case errors.Is(err, domain.ErrConflict):
		return BulkFailConflict
	}
	return BulkFailWrite
}
