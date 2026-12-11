package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Journal events of the merge lifecycle.
const (
	// JournalMerge records one applied two-phase merge.
	JournalMerge = "merge"
	// JournalMergeRollback records one rollback of a merge manifest.
	JournalMergeRollback = "merge-rollback"
)

// MergeOptions selects a two-phase merge. DryRun only plans; Apply writes.
type MergeOptions struct {
	ProjectID string
	// Survivor keeps its identity and absorbs the duplicates.
	Survivor string
	// Duplicates are the records to absorb.
	Duplicates []string
	// DryRun returns the plan and never writes, even when Apply is set.
	DryRun bool
	// Apply writes the plan. Without it the call only plans.
	Apply bool
}

// MergeResult is the plan plus, when applied, the manifest and touched files.
type MergeResult struct {
	Plan     ports.MergePlan
	Applied  bool
	Manifest string
	Files    []ports.MergeFile
}

// MergeRollbackResult is the restored state of one merge.
type MergeRollbackResult struct {
	Manifest          string
	Files             []ports.MergeFile
	Conflicts         []string
	AlreadyRolledBack bool
	Reindexed         bool
}

// mergeStore returns the store's two-phase merge capability.
func (a *App) mergeStore() (ports.RecordMerger, error) {
	if err := a.requireStore(); err != nil {
		return nil, err
	}
	merger, ok := a.deps.Store.(ports.RecordMerger)
	if !ok {
		return nil, fmt.Errorf("%w: this store cannot merge records (local and git modes only)", domain.ErrUnsupported)
	}
	return merger, nil
}

// PlanMerge computes a merge plan without writing. Conflicts are reported in
// the plan; a protected record or an unknown project is an error.
func (a *App) PlanMerge(ctx context.Context, opts MergeOptions) (ports.MergePlan, error) {
	merger, err := a.mergeStore()
	if err != nil {
		return ports.MergePlan{}, err
	}
	project, err := a.ensureProject(ctx, opts.ProjectID, false)
	if err != nil {
		return ports.MergePlan{}, err
	}
	survivor := strings.TrimSpace(opts.Survivor)
	if survivor == "" {
		return ports.MergePlan{}, domain.NewValidationError("survivor", "is required")
	}
	plan, err := merger.PlanMerge(ctx, ports.MergeRequest{
		ProjectID: project.ID, Survivor: survivor, Duplicates: opts.Duplicates,
	})
	if err != nil {
		return ports.MergePlan{}, err
	}
	if err := a.checkMergeProtection(project.ID, plan); err != nil {
		return plan, err
	}
	return plan, nil
}

// Merge plans and, unless the caller asked only for a plan, applies the merge.
// The apply is idempotent: repeating a merge that already happened writes
// nothing. A conflicting plan is refused before any write.
func (a *App) Merge(ctx context.Context, opts MergeOptions) (MergeResult, error) {
	plan, err := a.PlanMerge(ctx, opts)
	result := MergeResult{Plan: plan}
	if err != nil {
		return result, err
	}
	if len(plan.Conflicts) > 0 {
		return result, domain.NewValidationError("merge", "the plan has conflicts: "+strings.Join(plan.Conflicts, "; "))
	}
	if opts.DryRun || !opts.Apply {
		return result, nil
	}
	if !plan.Changed {
		return result, nil
	}
	merger, err := a.mergeStore()
	if err != nil {
		return result, err
	}
	outcome, err := merger.ApplyMerge(ctx, plan)
	result.Applied = err == nil
	result.Manifest = outcome.Manifest
	result.Files = outcome.Files
	if err != nil {
		return result, err
	}
	ids := mergeTouchedIDs(plan)
	indexErr := a.refreshMergeIndex(ctx, plan.ProjectID, ids)
	journalErr := a.journalWrite(ctx, JournalMerge, plan.ProjectID, plan.Survivor.ID,
		fmt.Sprintf("merged %d into %s", len(plan.Duplicates), plan.Survivor.ID))
	if indexErr != nil {
		return result, fmt.Errorf("merge %s applied but the search index update failed: %w", plan.Survivor.ID, indexErr)
	}
	if journalErr != nil {
		return result, fmt.Errorf("merge %s applied but the journal append failed: %w", plan.Survivor.ID, journalErr)
	}
	return result, nil
}

// RollbackMerge restores one merge manifest byte for byte and rebuilds the
// derived index from the restored records. When the store offers proposal
// locks, the locks of every proposal a restored record was promoted from are
// held (taken in sorted id order) around the proposal check and the restore.
func (a *App) RollbackMerge(ctx context.Context, manifest string) (MergeRollbackResult, error) {
	merger, err := a.mergeStore()
	if err != nil {
		return MergeRollbackResult{}, err
	}
	guard, err := a.mergeRollbackGuard(ctx, manifest)
	if err != nil {
		return MergeRollbackResult{}, err
	}
	var outcome ports.RollbackOutcome
	err = a.withProposalLocks(ctx, guard.projectID, guard.proposalIDs(), func() error {
		if err := a.checkMergeRollbackProposals(ctx, guard); err != nil {
			return err
		}
		var err error
		outcome, err = merger.RollbackMerge(ctx, manifest)
		return err
	})
	result := MergeRollbackResult{
		Manifest: outcome.Manifest, Files: outcome.Files,
		Conflicts: outcome.Conflicts, AlreadyRolledBack: outcome.AlreadyRolledBack,
	}
	if err != nil {
		return result, err
	}
	if outcome.AlreadyRolledBack {
		return result, nil
	}
	if a.deps.Index != nil {
		if _, reindexErr := a.Reindex(ctx, IndexOptions{}); reindexErr != nil {
			a.markIndexDirty()
			return result, fmt.Errorf("merge rollback restored the records but the index rebuild failed: %w", reindexErr)
		}
		result.Reindexed = true
	}
	if err := a.journalWrite(ctx, JournalMergeRollback, "", "",
		"restored "+outcome.Manifest); err != nil {
		return result, fmt.Errorf("merge rollback restored the records but the journal append failed: %w", err)
	}
	return result, nil
}

// mergeRollbackGuard is what a merge rollback would bring back from the
// trash: the absorbed records and the proposal each was promoted from.
type mergeRollbackGuard struct {
	manifest  string
	projectID string
	kind      string
	survivor  string
	// duplicates maps an absorbed record id to its source.proposal_id ("" for
	// none), in manifest order through order.
	duplicates map[string]string
	order      []string
}

// proposalIDs lists the distinct proposal ids of the absorbed records.
func (g mergeRollbackGuard) proposalIDs() []string {
	var ids []string
	for _, id := range g.order {
		if proposalID := g.duplicates[id]; proposalID != "" {
			ids = append(ids, proposalID)
		}
	}
	return ids
}

// mergeRollbackGuard reads the manifest and the trash without writing. A
// store that cannot read a manifest that way, or a manifest that cannot be
// read, already rolled back or without duplicates, yields an empty guard: the
// rollback itself reports those.
func (a *App) mergeRollbackGuard(ctx context.Context, manifest string) (mergeRollbackGuard, error) {
	reader, ok := a.deps.Store.(ports.MergeManifestReader)
	if !ok {
		return mergeRollbackGuard{}, nil
	}
	editor, ok := a.deps.Store.(ports.RecordEditor)
	if !ok {
		return mergeRollbackGuard{}, nil
	}
	summary, err := reader.MergeManifestRecords(ctx, manifest)
	if err != nil || summary.RolledBack || len(summary.Duplicates) == 0 {
		return mergeRollbackGuard{}, nil
	}
	trashed, err := editor.ListTrash(ctx, summary.ProjectID)
	if err != nil {
		return mergeRollbackGuard{}, fmt.Errorf("check merge rollback %s: list trash: %w", manifest, err)
	}
	proposals := make(map[string]string, len(trashed))
	for _, item := range trashed {
		proposals[item.ID] = item.ProposalID
	}
	guard := mergeRollbackGuard{
		manifest: summary.Manifest, projectID: summary.ProjectID, kind: summary.Kind,
		survivor: summary.Survivor, duplicates: map[string]string{},
	}
	for _, id := range summary.Duplicates {
		guard.duplicates[id] = proposals[id]
		guard.order = append(guard.order, id)
	}
	return guard, nil
}

// withProposalLocks runs fn holding the proposal locks of ids in projectID,
// taken in sorted order (duplicates once) and released in reverse. Every
// other path holds at most one proposal lock, so the order cannot deadlock.
// A store without proposal locks runs fn directly.
func (a *App) withProposalLocks(ctx context.Context, projectID string, ids []string, fn func() error) error {
	locker, ok := a.deps.Proposals.(ports.ProposalLocker)
	if !ok || len(ids) == 0 {
		return fn()
	}
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)
	sorted = slices.Compact(sorted)
	var nest func(index int) error
	nest = func(index int) error {
		if index == len(sorted) {
			return fn()
		}
		return locker.WithProposalLock(ctx, projectID, sorted[index], func(context.Context) error { return nest(index + 1) })
	}
	return nest(0)
}

// checkMergeRollbackProposals runs, before a merge rollback writes anything,
// the restore check for every record the rollback brings back from the trash:
// a duplicate promoted from a proposal whose proposal another live record
// (outside this merge) now holds would leave two records for one proposal, so
// the whole rollback is refused naming the live holder.
func (a *App) checkMergeRollbackProposals(ctx context.Context, guard mergeRollbackGuard) error {
	merged := map[string]bool{guard.survivor: true}
	for _, id := range guard.order {
		merged[id] = true
	}
	records := newPromotedRecordIndex(guard.projectID)
	for _, id := range guard.order {
		proposalID := guard.duplicates[id]
		if proposalID == "" {
			continue
		}
		holder, found, err := records.lookup(ctx, a, guard.projectID, proposalID)
		if err != nil {
			return fmt.Errorf("check merge rollback %s: %w", guard.manifest, err)
		}
		if found && !merged[holder.ID] {
			return fmt.Errorf("%w: merge rollback %s would restore %s %s, but %s %s already holds its proposal %s; "+
				"trash one of them first (brain record trash %s --project %s --yes); nothing was restored",
				domain.ErrConflict, guard.manifest, guard.kind, id, holder.Kind, holder.ID, proposalID,
				holder.ID, guard.projectID)
		}
	}
	return nil
}

// checkMergeProtection refuses a merge that would edit a protected project or
// a protected record directory. The survivor and every duplicate are checked,
// so a protected record cannot be absorbed by a merge.
func (a *App) checkMergeProtection(projectID string, plan ports.MergePlan) error {
	records := make([]ports.MergeRecord, 0, len(plan.Duplicates)+len(plan.AlreadyMerged)+1)
	records = append(records, plan.Survivor)
	records = append(records, plan.Duplicates...)
	for _, record := range records {
		if record.ID == "" {
			continue
		}
		if err := a.checkProtectedSelector(projectID, record.Kind, record.Title, false); err != nil {
			return err
		}
	}
	return nil
}

// mergeTouchedIDs lists the record ids a merge changed or removed.
func mergeTouchedIDs(plan ports.MergePlan) []string {
	seen := map[string]struct{}{plan.Survivor.ID: {}}
	for _, record := range plan.Duplicates {
		seen[record.ID] = struct{}{}
	}
	for _, record := range plan.AlreadyMerged {
		seen[record.ID] = struct{}{}
	}
	for _, link := range plan.Links {
		seen[link.SourceID] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	return out
}

// refreshMergeIndex re-projects the records a merge touched: a live record is
// upserted, a trashed duplicate is removed from the index.
func (a *App) refreshMergeIndex(ctx context.Context, projectID string, ids []string) error {
	if a.deps.Index == nil {
		return nil
	}
	for _, id := range ids {
		record, err := a.GetRecord(ctx, projectID, id)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			if deleteErr := a.deps.Index.Delete(ctx, indexKey(projectID, id)); deleteErr != nil {
				a.markIndexDirty()
				return deleteErr
			}
		case err != nil:
			a.markIndexDirty()
			return err
		default:
			if err := a.upsertIndex(ctx, recordDocument(record)); err != nil {
				return err
			}
		}
	}
	return nil
}
