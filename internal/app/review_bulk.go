package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// BulkReviewOptions selects the imported records of one connection to mark
// reviewed (spec S8 WP2, Q-S8-3: the trust step after a sampled check).
type BulkReviewOptions struct {
	// ConnectionID is the primary origin system of the records; required.
	ConnectionID string
	// ProjectID is the project; empty resolves the current project like
	// `brain record review` does (the CLI passes the resolved id).
	ProjectID string
	// Limit reviews at most this many records; 0 means no limit.
	Limit int
	// Yes confirms the run; required unless DryRun is set.
	Yes bool
	// DryRun counts what the run would review and writes nothing.
	DryRun bool
}

// Failure reason classes of a bulk review.
const (
	BulkReviewFailWrite = "write"
	// BulkReviewFailJournal: the review is stored but its journal line could
	// not be appended (`brain doctor` reports the gap).
	BulkReviewFailJournal = "journal"
)

// BulkReviewResult is the summary of one bulk review. Selected counts every
// record of the project whose primary origin is the connection.
type BulkReviewResult struct {
	ProjectID       string
	ConnectionID    string
	Selected        int
	Reviewed        int
	AlreadyReviewed int
	// SkippedMalformed counts quarantined records whose origin is malformed:
	// review cannot repair them, so they stay quarantined until a hand edit.
	SkippedMalformed int
	Failed           int
	Remaining        int
	DryRun           bool
	Interrupted      bool
	// RecordIDs are the records this run reviewed, in id order.
	RecordIDs []string
	Failures  []BulkFailure
}

// ReviewBySource marks reviewed every unreviewed record whose primary origin
// is one connection, through the same review step as `brain record review
// <id>` (reviewOne): same reviewer identity, same journal line. Records of any
// other origin are never touched.
func (a *App) ReviewBySource(ctx context.Context, opts BulkReviewOptions) (BulkReviewResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := a.requireStore(); err != nil {
		return BulkReviewResult{}, err
	}
	connectionID := strings.TrimSpace(opts.ConnectionID)
	if connectionID == "" {
		return BulkReviewResult{}, domain.NewValidationError("source", "a connection id is required")
	}
	if opts.Limit < 0 {
		return BulkReviewResult{}, domain.NewValidationError("limit", "must not be negative")
	}
	if !opts.DryRun && !opts.Yes {
		return BulkReviewResult{}, domain.NewValidationError("yes", "bulk review needs --yes (or --dry-run to preview)")
	}
	// The setup reads are short and write nothing; a cancel is honoured
	// between records, so an interrupted run always reports its summary.
	setup := context.WithoutCancel(ctx)
	if err := a.checkReviewConnection(setup, connectionID); err != nil {
		return BulkReviewResult{}, err
	}
	reviewer, ok := a.deps.Store.(ports.RecordReviewer)
	if !ok {
		return BulkReviewResult{}, fmt.Errorf("%w: reviewing records is not supported by this store", domain.ErrUnsupported)
	}
	project, err := a.ensureProject(setup, opts.ProjectID, false)
	if err != nil {
		return BulkReviewResult{}, err
	}
	records, err := a.recordsOfOrigin(setup, project.ID, connectionID)
	if err != nil {
		return BulkReviewResult{}, err
	}
	result := BulkReviewResult{ProjectID: project.ID, ConnectionID: connectionID, Selected: len(records), DryRun: opts.DryRun}
	processed := 0
	for _, record := range records {
		if opts.Limit > 0 && result.Reviewed >= opts.Limit {
			break
		}
		if ctx.Err() != nil {
			result.Interrupted = true
			break
		}
		if !a.reviewBySourceOne(ctx, reviewer, project.ID, record, opts.DryRun, &result) {
			result.Interrupted = true
			break
		}
		processed++
	}
	result.Remaining = len(records) - processed
	return result, nil
}

// reviewBySourceOne reviews one selected record. It returns false when the
// context was cancelled during the write; the record is then not counted.
func (a *App) reviewBySourceOne(ctx context.Context, reviewer ports.RecordReviewer, projectID string,
	record Record, dryRun bool, result *BulkReviewResult) bool {
	summary := record.Summary()
	switch {
	case !record.Quarantined():
		result.AlreadyReviewed++
		return true
	case !record.NeedsReview():
		result.SkippedMalformed++
		return true
	case dryRun:
		result.Reviewed++
		return true
	}
	reviewed, err := a.reviewOne(ctx, reviewer, nil, projectID, record, ReviewRecordOptions{})
	switch {
	case err == nil:
		result.Reviewed++
		result.RecordIDs = append(result.RecordIDs, reviewed.ID)
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return false
	case reviewed.ID != "":
		// The review is stored; only its journal line is missing.
		result.Failed++
		result.Failures = append(result.Failures, BulkFailure{ID: summary.ID, Reason: BulkReviewFailJournal})
	default:
		result.Failed++
		result.Failures = append(result.Failures, BulkFailure{ID: summary.ID, Reason: BulkReviewFailWrite})
	}
	return true
}

// recordsOfOrigin lists the notes, decisions, attempts and handoffs of the
// project whose primary origin system is connectionID, in id order.
func (a *App) recordsOfOrigin(ctx context.Context, projectID, connectionID string) ([]Record, error) {
	records, err := a.projectRecords(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(records))
	for _, record := range records {
		if recordOriginSystem(record.Source()) == connectionID {
			out = append(out, record)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Summary().ID < out[j].Summary().ID })
	return out, nil
}

// recordOriginSystem is the system of the record's primary origin: the
// connection a promotion recorded, or the system derived from the external
// id. A record without a source has none.
func recordOriginSystem(source *domain.SourceRef) string {
	if source == nil {
		return ""
	}
	if primary, ok := source.PrimaryOrigin(); ok {
		return primary.System
	}
	return source.ConnectionID
}

// checkReviewConnection refuses a connection id that is not in the catalogue:
// a typo must not look like a connection without records. Any existing
// connection qualifies; review only lifts the quarantine.
func (a *App) checkReviewConnection(ctx context.Context, connectionID string) error {
	if a.deps.Connections == nil {
		return notImplemented("record review --source: connection catalogue")
	}
	_, err := a.deps.Connections.Get(ctx, connectionID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.NewValidationError("source", fmt.Sprintf("unknown connection %q", connectionID))
	}
	if err != nil {
		return fmt.Errorf("load connection: %w", err)
	}
	return nil
}
