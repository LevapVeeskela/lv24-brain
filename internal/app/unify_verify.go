package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// `brain unify verify` (spec S8 WP1): a read-only answer to "was the store
// read completely, and was nothing lost on the way to records". It runs a
// list of checks over one memory connection; nothing is written and nothing
// is run. Details never carry memory text, paths or credentials.

// Check statuses.
const (
	VerifyPass          = "pass"
	VerifyFail          = "fail"
	VerifyNotApplicable = "not_applicable"
)

// Check ids.
const (
	VerifyDigestReconciles = "digest_reconciles"
	VerifySourceCount      = "source_count"
	VerifyLastRunClean     = "last_run_clean"
	VerifySampleMatches    = "sample_matches"
	VerifyFingerprint      = "fingerprint"
	VerifyStage            = "stage"
)

// Stages --expect-stage accepts.
const (
	// VerifyStageProposed: every memory the digest would propose has a
	// proposal written.
	VerifyStageProposed = "proposed"
	// VerifyStagePromoted: in addition, no written proposal is still waiting
	// to be promoted or dismissed.
	VerifyStagePromoted = "promoted"
)

// DefaultVerifySeed is the sample seed when none is given.
const DefaultVerifySeed uint64 = 1

// MaxVerifySample bounds --sample.
const MaxVerifySample = 10000

var fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// UnifyVerifyOptions selects the connection and the checks.
type UnifyVerifyOptions struct {
	// ConnectionID is the memory connection (required).
	ConnectionID string
	// ProjectID is the project of the digest dry run and the sample; empty
	// resolves it like the report.
	ProjectID string
	// Sample, when positive, runs sample_matches over that many records.
	Sample int
	// Seed orders the sample; zero selects DefaultVerifySeed.
	Seed uint64
	// FingerprintOnly returns the current fingerprint and runs no check.
	FingerprintOnly bool
	// ExpectFingerprint, when set, runs the fingerprint check against it.
	ExpectFingerprint string
	// ExpectStage, when set (VerifyStageProposed or VerifyStagePromoted),
	// runs the stage check.
	ExpectStage string
	// MemoryProviders, Runs: as in UnifyReportOptions.
	MemoryProviders []string
	Runs            ports.ConnectorRunStore
	// Sources builds the connection's source for the store count and the
	// fingerprint; nil makes source_count not applicable.
	Sources ports.SourceLookup
}

// UnifyVerifyCheck is one check. Numbers are named counts; MismatchIDs lists
// record ids only.
type UnifyVerifyCheck struct {
	ID          string         `json:"id"`
	Status      string         `json:"status"`
	Numbers     map[string]int `json:"numbers,omitempty"`
	Detail      string         `json:"detail"`
	MismatchIDs []string       `json:"mismatched_records,omitempty"`
}

// UnifyVerifyResult is the result of App.UnifyVerify.
type UnifyVerifyResult struct {
	ConnectionID string             `json:"connection"`
	Provider     string             `json:"provider"`
	ProjectID    string             `json:"project,omitempty"`
	Fingerprint  string             `json:"fingerprint,omitempty"`
	Checks       []UnifyVerifyCheck `json:"checks"`
	// Passed is false when any check failed.
	Passed bool `json:"passed"`
}

// UnifyVerify runs the checks over one memory connection. An unknown or
// non-memory connection, an unknown project, conflicting options and a
// fingerprint asked of a store without one are validation errors.
func (a *App) UnifyVerify(ctx context.Context, opts UnifyVerifyOptions) (UnifyVerifyResult, error) {
	if a.deps.Connections == nil || a.deps.Items == nil || a.deps.Proposals == nil {
		return UnifyVerifyResult{}, notImplemented("unify verify: raw zone and proposals")
	}
	if err := validateVerifyOptions(&opts); err != nil {
		return UnifyVerifyResult{}, err
	}
	var err error
	if opts.ProjectID, err = a.unifyProject(ctx, opts.ProjectID); err != nil {
		return UnifyVerifyResult{}, err
	}
	connections, err := a.unifyConnections(ctx, UnifyReportOptions{ConnectionID: opts.ConnectionID, MemoryProviders: opts.MemoryProviders})
	if err != nil {
		return UnifyVerifyResult{}, err
	}
	connection := connections[0]
	result := UnifyVerifyResult{ConnectionID: connection.ID, Provider: connection.Provider, Checks: []UnifyVerifyCheck{}}
	var fingerprintErr error
	if opts.FingerprintOnly || opts.ExpectFingerprint != "" {
		result.Fingerprint, fingerprintErr = a.verifyFingerprint(ctx, opts)
		if fingerprintErr != nil && (opts.FingerprintOnly || errors.Is(fingerprintErr, domain.ErrValidation) || ctx.Err() != nil) {
			return UnifyVerifyResult{}, fingerprintErr
		}
	}
	if !opts.FingerprintOnly {
		if err := a.runVerifyChecks(ctx, connection, opts, &result, fingerprintErr); err != nil {
			return UnifyVerifyResult{}, err
		}
	}
	result.Passed = true
	for _, check := range result.Checks {
		if check.Status == VerifyFail {
			result.Passed = false
		}
	}
	return result, nil
}

func validateVerifyOptions(opts *UnifyVerifyOptions) error {
	if strings.TrimSpace(opts.ConnectionID) == "" {
		return domain.NewValidationError("source", "is required")
	}
	if opts.Sample < 0 || opts.Sample > MaxVerifySample {
		return domain.NewValidationError("sample", fmt.Sprintf("must be between 0 (no sample) and %d", MaxVerifySample))
	}
	opts.ExpectFingerprint = strings.ToLower(strings.TrimSpace(opts.ExpectFingerprint))
	if opts.ExpectFingerprint != "" && !fingerprintPattern.MatchString(opts.ExpectFingerprint) {
		return domain.NewValidationError("expect-fingerprint", "must be 64 hex digits")
	}
	opts.ExpectStage = strings.ToLower(strings.TrimSpace(opts.ExpectStage))
	if opts.ExpectStage != "" && opts.ExpectStage != VerifyStageProposed && opts.ExpectStage != VerifyStagePromoted {
		return domain.NewValidationError("expect-stage", "must be "+VerifyStageProposed+" or "+VerifyStagePromoted)
	}
	if opts.FingerprintOnly && (opts.ExpectFingerprint != "" || opts.Sample > 0 || opts.ExpectStage != "") {
		return domain.NewValidationError("fingerprint", "runs alone; drop --sample, --expect-fingerprint and --expect-stage")
	}
	if opts.Seed == 0 {
		opts.Seed = DefaultVerifySeed
	}
	return nil
}

// verifyFingerprint reads the current fingerprint. A store without one (a
// network store), a missing source lookup and a connection the lookup does
// not know are validation errors; a store held open wraps
// ports.ErrStoreInUse with a content-free message.
func (a *App) verifyFingerprint(ctx context.Context, opts UnifyVerifyOptions) (string, error) {
	if opts.Sources == nil {
		return "", domain.NewValidationError("fingerprint", "no source lookup is available in this mode")
	}
	source, ok, err := opts.Sources.Source(ctx, opts.ConnectionID)
	if err != nil {
		return "", fmt.Errorf("build the source of connection %q: %w", opts.ConnectionID, err)
	}
	if !ok {
		return "", domain.NewValidationError("source", fmt.Sprintf("unknown connection %q", opts.ConnectionID))
	}
	unsupported := domain.NewValidationError("fingerprint", "this connection's store has no file fingerprint (network stores have none)")
	fingerprinter, isFingerprinter := source.(ports.SourceFingerprinter)
	if !isFingerprinter {
		return "", unsupported
	}
	sum, err := fingerprinter.Fingerprint(ctx)
	switch {
	case errors.Is(err, domain.ErrUnsupported):
		return "", unsupported
	case errors.Is(err, ports.ErrStoreInUse):
		return "", fmt.Errorf("fingerprint: %w (a SQLite -wal, -shm or non-empty -journal file exists); "+
			"close the program that owns it and try again", ports.ErrStoreInUse)
	case err != nil:
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", errors.New("fingerprint: the store could not be fingerprinted; see brain connection check " + opts.ConnectionID)
	}
	return sum, nil
}

// runVerifyChecks runs the checks A to E that the options ask for.
// fingerprintErr is the error of the fingerprint the options expect.
func (a *App) runVerifyChecks(ctx context.Context, connection domain.Connection, opts UnifyVerifyOptions,
	result *UnifyVerifyResult, fingerprintErr error) error {
	items, err := a.countItems(ctx, connection.ID)
	if err != nil {
		return err
	}
	run, err := newestConnectionRun(ctx, opts.Runs, connection)
	if err != nil {
		return err
	}
	counts, projectID, err := a.verifyDigest(ctx, connection, opts.ProjectID, items)
	if err != nil {
		return err
	}
	stored, err := a.countProposals(ctx, projectID, connection.ID)
	if err != nil {
		return err
	}
	open := stored.Open()
	countCheck, err := a.verifySourceCount(ctx, connection, opts, items)
	if err != nil {
		return err
	}
	result.ProjectID = projectID
	result.Checks = append(result.Checks, digestCheck(counts, open), countCheck, verifyLastRun(connection, run))
	if opts.Sample > 0 {
		sample, err := a.verifySample(ctx, connection, projectID, opts.Sample, opts.Seed)
		if err != nil {
			return err
		}
		result.Checks = append(result.Checks, sample)
	}
	if opts.ExpectFingerprint != "" {
		result.Checks = append(result.Checks, fingerprintCheck(result.Fingerprint, opts.ExpectFingerprint, fingerprintErr))
	}
	if opts.ExpectStage != "" {
		result.Checks = append(result.Checks, stageCheck(counts, open, opts.ExpectStage))
	}
	return nil
}

// verifyDigest runs the memory digest dry run the report uses (the input of
// check A and of the stage check) and returns its counts and project.
func (a *App) verifyDigest(ctx context.Context, connection domain.Connection, projectID string, items UnifyItems) (ProposalDigestCounts, string, error) {
	var reading *SourceSpaceReading
	if state := a.unifyVectorState(ctx); state.Status == UnifyVectorsOn {
		reading = a.reportedSourceSpace(ctx, connection.ID, *state.ActiveSpace)
	}
	digest, err := a.proposalDigest(ctx, ProposalDigestOptions{
		ConnectionID: connection.ID, ProjectID: projectID, All: true,
		Limit: max(1, items.Live+items.Tombstoned), Rules: []string{ProposalRuleMemory},
	}, reading)
	if err != nil {
		return ProposalDigestCounts{}, "", err
	}
	return digest.Counts, digest.ProjectID, nil
}

// notProposed is the number of items the dry run would propose that have no
// proposal yet: a dry run counts an item as Created only when no proposal
// with its deterministic id exists.
func notProposed(counts ProposalDigestCounts) int { return counts.Created }

// digestCheck is check A: it reconciles the counts of a digest dry run. The
// proposal progress (not_proposed, and pending: the stored pending and stale
// proposals, UnifyProposals.Open) is reported, not judged; the stage check
// judges it.
func digestCheck(counts ProposalDigestCounts, pending int) UnifyVerifyCheck {
	propose := counts.Created + counts.Updated + counts.Unchanged
	accounted := counts.Duplicates + counts.ImportedElsewhere + counts.RemovedEarlier + counts.TooShort + counts.Skipped + propose
	check := UnifyVerifyCheck{ID: VerifyDigestReconciles, Status: VerifyPass, Numbers: map[string]int{
		"scanned": counts.Scanned, "duplicates": counts.Duplicates, "too_short": counts.TooShort,
		"skipped": counts.Skipped, "would_propose": propose,
		"imported_elsewhere": counts.ImportedElsewhere, "removed_earlier": counts.RemovedEarlier,
		"not_proposed": notProposed(counts), "pending": pending,
	}, Detail: "every scanned item is a duplicate, imported elsewhere, removed earlier, too short, skipped or would be proposed"}
	switch {
	case counts.Truncated:
		check.Status, check.Detail = VerifyFail, "the dry run stopped at its limit, so it did not see every item"
	case accounted != counts.Scanned:
		check.Status = VerifyFail
		check.Detail = fmt.Sprintf("%d scanned items are not accounted for", counts.Scanned-accounted)
	}
	if progress := proposalProgress(counts, pending); progress != "" {
		check.Detail += "; " + progress
	}
	return check
}

// proposalProgress says in words how many items still lack a proposal and
// how many proposals still wait for promote or dismiss; empty when none.
func proposalProgress(counts ProposalDigestCounts, pending int) string {
	var parts []string
	if n := notProposed(counts); n > 0 {
		parts = append(parts, fmt.Sprintf("%d items have no proposal yet", n))
	}
	if pending > 0 {
		parts = append(parts, fmt.Sprintf("%d proposals are not promoted or dismissed yet", pending))
	}
	return strings.Join(parts, "; ")
}

// stageCheck is the opt-in stage check: proposed passes when every item the
// digest would propose has a proposal; promoted also needs no stored proposal
// of the connection left pending or stale (pending, UnifyProposals.Open). It
// agrees with MigrationStage, which `brain unify report` prints. A truncated
// dry run fails it, since it did not see every item.
func stageCheck(counts ProposalDigestCounts, pending int, stage string) UnifyVerifyCheck {
	missing := notProposed(counts)
	check := UnifyVerifyCheck{ID: VerifyStage, Status: VerifyFail,
		Numbers: map[string]int{"not_proposed": missing, "pending": pending}}
	switch {
	case counts.Truncated:
		check.Detail = "the dry run stopped at its limit, so the stage " + stage + " cannot be confirmed"
	case missing > 0 && stage == VerifyStagePromoted:
		check.Detail = fmt.Sprintf("stage %s not reached: %d items have no proposal yet and %d proposals are pending", stage, missing, pending)
	case missing > 0:
		check.Detail = fmt.Sprintf("stage %s not reached: %d items have no proposal yet", stage, missing)
	case pending > 0 && stage == VerifyStagePromoted:
		check.Detail = fmt.Sprintf("stage %s not reached: %d proposals are not promoted or dismissed yet", stage, pending)
	case stage == VerifyStagePromoted:
		check.Status, check.Detail = VerifyPass, "every memory to propose has a proposal and none is left pending"
	default:
		check.Status, check.Detail = VerifyPass, "every memory to propose has a proposal"
	}
	return check
}

// verifySourceCount is check B: the store's own count against the live (and
// tombstoned) raw items. A difference passes only when the skips the source
// reports and the host skips of the recorded runs explain it exactly.
func (a *App) verifySourceCount(ctx context.Context, connection domain.Connection, opts UnifyVerifyOptions,
	items UnifyItems) (UnifyVerifyCheck, error) {
	check := UnifyVerifyCheck{ID: VerifySourceCount, Status: VerifyNotApplicable}
	counter, deletes, reason := buildCounter(ctx, opts.Sources, connection.ID)
	if counter == nil {
		check.Detail = reason
		if reason == verifyBuildFailed {
			check.Status = VerifyFail
		}
		return check, nil
	}
	count, err := counter.CountMemories(ctx)
	if err != nil {
		return countErrorCheck(ctx, check, connection.ID, err)
	}
	host, err := connectionHostSkips(ctx, opts.Runs, connection, count.Rescans)
	if err != nil {
		return UnifyVerifyCheck{}, err
	}
	return compareCount(check, count, deletes, items, host), nil
}

// countErrorCheck maps a count error: unsupported is not applicable, a part
// Read skips whole and any other error fail. Only the base name of the part
// reaches the detail.
func countErrorCheck(ctx context.Context, check UnifyVerifyCheck, connectionID string, err error) (UnifyVerifyCheck, error) {
	var unread *ports.UnreadPartError
	switch {
	case ctx.Err() != nil:
		return UnifyVerifyCheck{}, ctx.Err()
	case errors.As(err, &unread):
		check.Status = VerifyFail
		check.Detail = fmt.Sprintf("a run skips a part of the store whole (%s), so its memories were never imported or counted", unread.Part)
	case errors.Is(err, ports.ErrUnreadPart):
		check.Status = VerifyFail
		check.Detail = "a run skips a part of the store whole, so its memories were never imported or counted"
	case errors.Is(err, domain.ErrUnsupported):
		check.Detail = "the source cannot count this store cheaply"
	default:
		check.Status = VerifyFail
		check.Detail = "the store could not be counted; see brain connection check " + connectionID
	}
	return check, nil
}

const verifyBuildFailed = "the source could not be built from the connection's configuration"

// buildCounter returns the connection's counter and whether its source marks
// deletes, or nil with the reason.
func buildCounter(ctx context.Context, lookup ports.SourceLookup, connectionID string) (ports.SourceCounter, bool, string) {
	if lookup == nil {
		return nil, false, "no source lookup is available in this mode"
	}
	source, ok, err := lookup.Source(ctx, connectionID)
	if err != nil || !ok {
		return nil, false, verifyBuildFailed
	}
	counter, isCounter := source.(ports.SourceCounter)
	if !isCounter {
		return nil, false, "the source cannot count its store"
	}
	return counter, source.Descriptor().Capabilities.Deletes, ""
}

// verifyRunHistory bounds the runs read to sum host skips; a list that
// reaches it may miss older runs.
const verifyRunHistory = 500

// hostSkips are the items the host rejected (ingest policy, validation) on
// the recorded runs of a connection.
type hostSkips struct {
	count int
	// runs is the number of runs counted.
	runs int
	// incomplete is true when the run history may miss older runs.
	incomplete bool
}

// connectionHostSkips sums the host skips that explain store rows missing
// from the raw zone. A source that resumes from checkpoints reads a rejected
// row once, so the skips of every recorded run add up; a source that reads
// the whole store on every run rejects it again each time, so only the
// newest run counts.
func connectionHostSkips(ctx context.Context, runs ports.ConnectorRunStore, connection domain.Connection, rescans bool) (hostSkips, error) {
	if runs == nil {
		return hostSkips{}, nil
	}
	stored, err := runs.ListConnectorRuns(ctx, connection.Provider, verifyRunHistory)
	if err != nil {
		return hostSkips{}, fmt.Errorf("list runs: %w", err)
	}
	out := hostSkips{incomplete: len(stored) >= verifyRunHistory}
	for _, run := range stored {
		if run.ConnectionID != connection.ID || run.Stats == nil {
			continue
		}
		out.count += run.Stats.Skipped
		out.runs++
		if rescans {
			break
		}
	}
	return out, nil
}

// compareCount is the rule of check B: store live − raw live must equal the
// skips the source reports plus the host skips, nothing else.
func compareCount(check UnifyVerifyCheck, count ports.SourceCount, deletes bool, items UnifyItems, host hostSkips) UnifyVerifyCheck {
	check.Numbers = map[string]int{"store_live": count.Live, "items_live": items.Live, "host_skipped": host.count, "runs_counted": host.runs}
	explained := host.count
	if count.SkipsCounted {
		check.Numbers["source_skipped"] = count.Skipped
		explained += count.Skipped
	}
	tombstonesMatch := true
	if deletes {
		check.Numbers["store_deleted"], check.Numbers["items_tombstoned"] = count.Deleted, items.Tombstoned
		tombstonesMatch = count.Deleted == items.Tombstoned
	}
	diff := count.Live - items.Live
	check.Status = VerifyFail
	switch {
	case !tombstonesMatch:
		check.Detail = fmt.Sprintf("the store marks %d deletes, the raw zone holds %d tombstones", count.Deleted, items.Tombstoned)
	case diff == explained && explained == 0:
		check.Status, check.Detail = VerifyPass, "the store and the raw zone hold the same number of memories"
	case diff == explained:
		check.Status = VerifyPass
		check.Detail = fmt.Sprintf("%d memories of the store are not in the raw zone; the skip counts explain all of them", diff)
	case host.incomplete && diff > explained:
		check.Detail = fmt.Sprintf("the store holds %d memories, the raw zone %d; the skip counts explain %d, and the run history "+
			"is incomplete (more than %d runs), so the host skips of older runs are unknown", count.Live, items.Live, explained, verifyRunHistory-1)
	case !count.SkipsCounted:
		check.Detail = fmt.Sprintf("the store holds %d memories, the raw zone %d; the host skips explain %d and the source does not "+
			"report what it skips, so the rest is unexplained", count.Live, items.Live, explained)
	default:
		check.Detail = fmt.Sprintf("the store holds %d memories, the raw zone %d; the skip counts explain %d of the difference of %d",
			count.Live, items.Live, explained, diff)
	}
	return check
}

// verifyLastRun is check C: the newest run finished ok and found nothing
// new or deleted, so the raw zone is current.
func verifyLastRun(connection domain.Connection, run *domain.ConnectorRun) UnifyVerifyCheck {
	check := UnifyVerifyCheck{ID: VerifyLastRunClean, Status: VerifyFail}
	hint := "; run brain connection run " + connection.ID + " and verify again"
	if run == nil {
		check.Detail = "no run of this connection is recorded" + hint
		return check
	}
	outcome := connectionRunOutcome(run.Status)
	if run.Stats == nil {
		check.Detail = "the newest run (" + outcome + ") recorded no item counts" + hint
		return check
	}
	stats := run.Stats
	check.Numbers = map[string]int{"seen": stats.Seen, "upserted": stats.Upserted, "deleted": stats.Deleted, "skipped": stats.Skipped}
	switch {
	case outcome != "ok":
		check.Detail = "the newest run did not finish ok (" + outcome + ")" + hint
	case stats.Truncated != "":
		check.Detail = "the newest run stopped before the end of the store" + hint
	case stats.Upserted != 0 || stats.Deleted != 0:
		check.Detail = "the newest run still found new, changed or deleted memories" + hint
	default:
		check.Status, check.Detail = VerifyPass, "the newest run finished ok and changed nothing"
	}
	return check
}

// sampleRecord is one promoted record of the connection: its kind and the
// text fields promote fills from the proposal.
type sampleRecord struct {
	id, externalID string
	kind           domain.ProposalKind
	text           string
}

// sampleCounts are the outcomes of the sampled records.
type sampleCounts struct {
	matched, notComparable, missing int
	mismatched                      []string
}

// verifySample is check D: n promoted records, chosen by seed, still carry
// the text promote derives from their raw item today. It fails on any
// mismatch and when nothing could be compared.
func (a *App) verifySample(ctx context.Context, connection domain.Connection, projectID string, n int, seed uint64) (UnifyVerifyCheck, error) {
	records, err := a.promotedRecords(ctx, connection.ID, projectID)
	if err != nil {
		return UnifyVerifyCheck{}, err
	}
	random := rand.New(rand.NewPCG(seed, seed))
	random.Shuffle(len(records), func(i, j int) { records[i], records[j] = records[j], records[i] })
	picked := records[:min(n, len(records))]
	var counts sampleCounts
	for _, record := range picked {
		if err := a.compareSampled(ctx, connection, projectID, record, &counts); err != nil {
			return UnifyVerifyCheck{}, err
		}
	}
	check := UnifyVerifyCheck{ID: VerifySampleMatches, Status: VerifyPass, MismatchIDs: counts.mismatched, Numbers: map[string]int{
		"sampled": len(picked), "matched": counts.matched, "mismatched": len(counts.mismatched),
		"not_comparable": counts.notComparable, "missing_item": counts.missing,
	}}
	check.Detail = sampleDetail(len(records), len(picked), n, counts)
	if len(counts.mismatched) > 0 || counts.matched == 0 {
		check.Status = VerifyFail
	}
	return check, nil
}

// compareSampled compares one record with the text promote would derive
// from its raw item now.
func (a *App) compareSampled(ctx context.Context, connection domain.Connection, projectID string, record sampleRecord, counts *sampleCounts) error {
	item, err := a.deps.Items.Get(ctx, domain.ItemRef{ConnectionID: connection.ID, ExternalID: record.externalID})
	switch {
	case errors.Is(err, domain.ErrNotFound) || err == nil && item.Deleted:
		counts.missing++
		return nil
	case err != nil:
		return fmt.Errorf("read item: %w", err)
	}
	expected, comparable := expectedRecordText(connection, projectID, item, record.kind)
	switch {
	case !comparable:
		counts.notComparable++
	case expected == record.text:
		counts.matched++
	default:
		counts.mismatched = append(counts.mismatched, record.id)
	}
	return nil
}

// expectedRecordText rebuilds the memory proposal of item with the digest
// rule and applies promote's mapping for the target kind (promote.go): a
// note's body, a decision's context, an attempt's hypothesis, result and
// reason. A memory now too short to propose yields no text (a mismatch);
// a proposal that cannot be rebuilt, or a note whose body would fall back to
// its (possibly overridden) title, is not comparable.
func expectedRecordText(connection domain.Connection, projectID string, item domain.Item, kind domain.ProposalKind) (string, bool) {
	match, ok := matchMemoryRule(item, nil)
	if !ok {
		return "", true
	}
	proposal, err := buildProposal(projectID, connection, item, match)
	if err != nil {
		return "", false
	}
	switch kind {
	case domain.ProposalNote:
		body := proposalNoteBody(proposal)
		if strings.TrimSpace(body) == "" {
			return "", false
		}
		return sampleText(body), true
	case domain.ProposalDecision:
		return sampleText(promoteDecisionContext(proposal)), true
	case domain.ProposalAttempt:
		return sampleText(promoteAttemptHypothesis(proposal), proposalSection(proposal, "Result"), promoteAttemptReason(proposal)), true
	default:
		return "", false
	}
}

// sampleText joins the normalised text fields of one record.
func sampleText(fields ...string) string {
	for index := range fields {
		fields[index] = domain.NormalizeMarkdown(fields[index])
	}
	return strings.Join(fields, "\x00")
}

func sampleDetail(total, picked, asked int, counts sampleCounts) string {
	if total == 0 {
		return "no promoted record of this connection exists in the project"
	}
	detail := "every compared record keeps the text promote derives from its memory"
	switch {
	case len(counts.mismatched) > 0:
		detail = fmt.Sprintf("%d sampled records differ from the text promote derives from their memory", len(counts.mismatched))
	case counts.matched == 0:
		detail = "no sampled record could be compared (its memory is gone or the record cannot be rebuilt)"
	}
	if picked < asked {
		detail += fmt.Sprintf("; only %d promoted records exist, all sampled", picked)
	}
	return detail
}

// promotedRecords lists the notes, decisions and attempts of the project
// whose primary source is the connection, sorted by id.
func (a *App) promotedRecords(ctx context.Context, connectionID, projectID string) ([]sampleRecord, error) {
	var out []sampleRecord
	add := func(source *domain.SourceRef, id string, kind domain.ProposalKind, fields ...string) {
		if source != nil && source.ConnectionID == connectionID && source.ExternalID != "" {
			out = append(out, sampleRecord{id: id, externalID: source.ExternalID, kind: kind, text: sampleText(fields...)})
		}
	}
	notes, err := a.listNotes(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list notes: %w", err)
	}
	for _, note := range notes {
		add(note.Source, note.ID, domain.ProposalNote, note.Body)
	}
	decisions, err := a.listDecisions(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	for _, decision := range decisions {
		add(decision.Source, decision.ID, domain.ProposalDecision, decision.Context)
	}
	attempts, err := a.listAttempts(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list attempts: %w", err)
	}
	for _, attempt := range attempts {
		add(attempt.Source, attempt.ID, domain.ProposalAttempt, attempt.Hypothesis, attempt.Result, attempt.Reason)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out, nil
}

// fingerprintCheck is check E. err is the error of taking the current
// fingerprint, if any.
func fingerprintCheck(current, expected string, err error) UnifyVerifyCheck {
	switch {
	case errors.Is(err, ports.ErrStoreInUse):
		return UnifyVerifyCheck{ID: VerifyFingerprint, Status: VerifyFail,
			Detail: "the store is in use (a SQLite side file exists), so it could not be fingerprinted; close the program that owns it and verify again"}
	case err != nil:
		return UnifyVerifyCheck{ID: VerifyFingerprint, Status: VerifyFail, Detail: "the store could not be fingerprinted"}
	case current == expected:
		return UnifyVerifyCheck{ID: VerifyFingerprint, Status: VerifyPass, Detail: "the store is byte-identical to the fingerprinted one"}
	default:
		return UnifyVerifyCheck{ID: VerifyFingerprint, Status: VerifyFail, Detail: "the store changed since the fingerprint was taken"}
	}
}
