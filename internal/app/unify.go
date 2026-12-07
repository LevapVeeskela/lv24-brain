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

// `brain unify report` (spec S3 §4.3, decisions before WP8): a read-only
// view, per memory connection, of what was read, what the memory digest
// would do with it, what was proposed and promoted, and where the vectors of
// the promoted records came from. Nothing is written: the digest runs as a
// dry run, the sidecar is only read and never created.

// unifyRunHistory bounds the runs read to find the last run of a connection.
const unifyRunHistory = 200

// Vector states of UnifyVectorState.Status.
const (
	UnifyVectorsOn  = "on"
	UnifyVectorsOff = "off"
)

// UnifyReportOptions selects the connections of a report.
type UnifyReportOptions struct {
	// ConnectionID limits the report to one connection; empty covers every
	// memory connection.
	ConnectionID string
	// ProjectID is the project of the digest dry run and the proposals;
	// empty resolves it per connection like `brain digest --source`.
	ProjectID string
	// MemoryProviders are the providers whose sources emit memory items. The
	// composition root takes them from the connector registry
	// (connectorbuild.Registry.ProvidersEmitting(domain.ItemMemory)), so app
	// holds no list of provider names.
	MemoryProviders []string
	// Runs is the connector run history; nil leaves LastRun empty.
	Runs ports.ConnectorRunStore
}

// UnifyReport is the result of App.UnifyReport.
type UnifyReport struct {
	GeneratedAt time.Time         `json:"generated_at"`
	Vectors     UnifyVectorState  `json:"vectors"`
	Connections []UnifyConnection `json:"connections"`
	Totals      UnifyTotals       `json:"totals"`
}

// UnifyVectorState says whether the vector columns could be filled.
type UnifyVectorState struct {
	// Status is on or off.
	Status string `json:"status"`
	// Reason says why the columns are off.
	Reason string `json:"reason,omitempty"`
	// ActiveSpace is the active space when known without a probe.
	ActiveSpace *domain.VectorSpace `json:"active_space,omitempty"`
}

// UnifyConnection is one memory connection.
type UnifyConnection struct {
	ConnectionID string `json:"connection"`
	Provider     string `json:"provider"`
	ProjectID    string `json:"project,omitempty"`
	// Problem is set when the digest part could not run (for example the
	// project is ambiguous); items and the last run are still filled.
	Problem   string         `json:"problem,omitempty"`
	Items     UnifyItems     `json:"items"`
	LastRun   *UnifyRun      `json:"last_run,omitempty"`
	Digest    UnifyDigest    `json:"digest"`
	Proposals UnifyProposals `json:"proposals"`
	Vectors   *UnifyVectors  `json:"vectors,omitempty"`
}

// UnifyItems counts the raw items of a connection.
type UnifyItems struct {
	Live       int `json:"live"`
	Tombstoned int `json:"tombstoned"`
}

// UnifyRun is the newest recorded run of a connection.
type UnifyRun struct {
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Status     string     `json:"status"`
	Seen       int        `json:"seen"`
	Upserted   int        `json:"upserted"`
	Unchanged  int        `json:"unchanged"`
	Deleted    int        `json:"deleted"`
}

// UnifyDigest is the memory digest dry run over every stored item.
type UnifyDigest struct {
	Scanned              int `json:"scanned"`
	Duplicates           int `json:"duplicates"`
	NearDuplicates       int `json:"near_duplicates"`
	VectorNearDuplicates int `json:"vector_near_duplicates"`
	TooShort             int `json:"too_short"`
	// Skipped counts items the digest passes over: proposals already
	// promoted, dismissed or stale, out-of-window and unmapped items.
	Skipped int `json:"skipped"`
	// WouldPropose counts the pending proposals a digest would hold:
	// created, updated or unchanged (near duplicates included). Scanned =
	// Duplicates + TooShort + Skipped + WouldPropose.
	WouldPropose int `json:"would_propose"`
	// Truncated is set when the dry run stopped at its limit.
	Truncated    bool                `json:"truncated"`
	VectorSignal *MemoryVectorSignal `json:"vector_signal,omitempty"`
}

// UnifyProposals counts the stored proposals of a connection by status.
type UnifyProposals struct {
	Pending   int `json:"pending"`
	Promoted  int `json:"promoted"`
	Dismissed int `json:"dismissed"`
	Stale     int `json:"stale"`
}

// UnifyVectors describes the vectors of the connection's records (records of
// the configured embedding kinds whose primary origin is the connection) in
// the active space.
type UnifyVectors struct {
	// Reused counts current vectors of origin foreign:<connection>.
	Reused int `json:"reused"`
	// ReEmbedded counts current vectors the local embedder produced.
	ReEmbedded int `json:"re_embedded"`
	// NotEmbedded counts records without a current vector.
	NotEmbedded int `json:"not_embedded"`
	// SourceSpace is the space the source reports now; zero when unknown.
	SourceSpace domain.VectorSpace `json:"source_space"`
	// SpaceStatus compares SourceSpace with the active space: equal,
	// normalised, different, unknown or error.
	SpaceStatus string `json:"space_status"`
	// Note explains counts that could not be read.
	Note string `json:"note,omitempty"`
}

// UnifyTotals sums the connections.
type UnifyTotals struct {
	Items     UnifyItems         `json:"items"`
	Digest    UnifyDigest        `json:"digest"`
	Proposals UnifyProposals     `json:"proposals"`
	Vectors   *UnifyVectorTotals `json:"vectors,omitempty"`
}

// UnifyVectorTotals sums the vector counts of the connections.
type UnifyVectorTotals struct {
	Reused      int `json:"reused"`
	ReEmbedded  int `json:"re_embedded"`
	NotEmbedded int `json:"not_embedded"`
}

// UnifyReport builds the report. An unknown or non-memory --source is a
// validation error; without it, a connection whose digest part cannot run is
// reported with Problem set.
func (a *App) UnifyReport(ctx context.Context, opts UnifyReportOptions) (UnifyReport, error) {
	if a.deps.Connections == nil || a.deps.Items == nil || a.deps.Proposals == nil {
		return UnifyReport{}, notImplemented("unify report: raw zone and proposals")
	}
	var err error
	if opts.ProjectID, err = a.unifyProject(ctx, opts.ProjectID); err != nil {
		return UnifyReport{}, err
	}
	connections, err := a.unifyConnections(ctx, opts)
	if err != nil {
		return UnifyReport{}, err
	}
	report := UnifyReport{GeneratedAt: a.now(), Vectors: a.unifyVectorState(ctx), Connections: []UnifyConnection{}}
	for _, connection := range connections {
		entry, err := a.unifyConnection(ctx, connection, opts, report.Vectors)
		if err != nil {
			return UnifyReport{}, fmt.Errorf("connection %s: %w", connection.ID, err)
		}
		report.Connections = append(report.Connections, entry)
	}
	report.Totals = unifyTotals(report)
	return report, nil
}

// unifyProject resolves --project once: an unknown id or alias is a
// validation error instead of a problem on every connection.
func (a *App) unifyProject(ctx context.Context, explicit string) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit == "" || a.deps.Store == nil {
		return explicit, nil
	}
	project, ok, err := a.LookupProject(ctx, explicit)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", domain.NewValidationError("project", fmt.Sprintf("%q is not a registered project id or alias", explicit))
	}
	return project.ID, nil
}

// unifyConnections returns the memory connections of the report.
func (a *App) unifyConnections(ctx context.Context, opts UnifyReportOptions) ([]domain.Connection, error) {
	memory := make(map[string]bool, len(opts.MemoryProviders))
	for _, provider := range opts.MemoryProviders {
		memory[provider] = true
	}
	id := strings.TrimSpace(opts.ConnectionID)
	if id == "" {
		all, err := a.deps.Connections.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list connections: %w", err)
		}
		out := make([]domain.Connection, 0, len(all))
		for _, connection := range all {
			if memory[connection.Provider] {
				out = append(out, connection)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out, nil
	}
	if err := domain.ValidateConnectionID("source", id); err != nil {
		return nil, err
	}
	connection, err := a.deps.Connections.Get(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.NewValidationError("source", fmt.Sprintf("unknown connection %q; see brain connection list", id))
	}
	if err != nil {
		return nil, fmt.Errorf("load connection %s: %w", id, err)
	}
	if !memory[connection.Provider] {
		return nil, domain.NewValidationError("source",
			fmt.Sprintf("connection %q (provider %s) does not read a memory store", id, connection.Provider))
	}
	return []domain.Connection{connection}, nil
}

// unifyVectorState decides once whether the vector columns can be filled:
// embeddings enabled and the active space known without a network call.
func (a *App) unifyVectorState(ctx context.Context) UnifyVectorState {
	if err := a.vectorsEnabled(); err != nil {
		return UnifyVectorState{Status: UnifyVectorsOff, Reason: a.vectorsOffReason(err)}
	}
	active := a.knownVectorSpace(ctx)
	if active.IsZero() {
		return UnifyVectorState{Status: UnifyVectorsOff, Reason: vectorSignalActiveUnknown}
	}
	return UnifyVectorState{Status: UnifyVectorsOn, ActiveSpace: &active}
}

func (a *App) unifyConnection(ctx context.Context, connection domain.Connection, opts UnifyReportOptions,
	vectors UnifyVectorState) (UnifyConnection, error) {
	entry := UnifyConnection{ConnectionID: connection.ID, Provider: connection.Provider}
	items, err := a.countItems(ctx, connection.ID)
	if err != nil {
		return entry, err
	}
	entry.Items = items
	if entry.LastRun, err = lastConnectionRun(ctx, opts.Runs, connection); err != nil {
		return entry, err
	}
	// The source space is read once per connection: the vector columns and
	// the digest's vector signal share it.
	var reading *SourceSpaceReading
	if vectors.Status == UnifyVectorsOn {
		reading = a.reportedSourceSpace(ctx, connection.ID, *vectors.ActiveSpace)
	}
	digest, err := a.proposalDigest(ctx, ProposalDigestOptions{
		ConnectionID: connection.ID, ProjectID: opts.ProjectID, All: true,
		Limit: max(1, items.Live+items.Tombstoned), Rules: []string{ProposalRuleMemory},
	}, reading)
	if errors.Is(err, domain.ErrValidation) && strings.TrimSpace(opts.ConnectionID) == "" {
		entry.Problem = err.Error()
		return entry, nil
	}
	if err != nil {
		return entry, err
	}
	entry.ProjectID = digest.ProjectID
	counts := digest.Counts
	entry.Digest = UnifyDigest{
		Scanned: counts.Scanned, Duplicates: counts.Duplicates, NearDuplicates: counts.NearDuplicates,
		VectorNearDuplicates: counts.VectorNearDuplicates, TooShort: counts.TooShort, Skipped: counts.Skipped,
		WouldPropose: counts.Created + counts.Updated + counts.Unchanged, Truncated: counts.Truncated,
		VectorSignal: digest.VectorSignal,
	}
	if entry.Proposals, err = a.countProposals(ctx, digest.ProjectID, connection.ID); err != nil {
		return entry, err
	}
	if vectors.Status == UnifyVectorsOn {
		if entry.Vectors, err = a.unifyVectors(ctx, connection.ID, digest.ProjectID, *vectors.ActiveSpace, reading); err != nil {
			return entry, err
		}
	}
	return entry, nil
}

// countItems counts the live and tombstoned raw items of a connection.
func (a *App) countItems(ctx context.Context, connectionID string) (UnifyItems, error) {
	var out UnifyItems
	cursor := ""
	for {
		page, err := a.deps.Items.List(ctx, connectionID, ports.ItemListOptions{Cursor: cursor, Limit: maxProposalScanPage, IncludeDeleted: true})
		if err != nil {
			return out, fmt.Errorf("list items: %w", err)
		}
		for _, item := range page.Items {
			if item.Deleted {
				out.Tombstoned++
			} else {
				out.Live++
			}
		}
		if page.NextCursor == "" || len(page.Items) == 0 {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

// lastConnectionRun returns the newest run of the connection among the
// newest unifyRunHistory runs of its provider.
func lastConnectionRun(ctx context.Context, runs ports.ConnectorRunStore, connection domain.Connection) (*UnifyRun, error) {
	run, err := newestConnectionRun(ctx, runs, connection)
	if err != nil || run == nil {
		return nil, err
	}
	out := &UnifyRun{StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Status: connectionRunOutcome(run.Status)}
	if run.Stats != nil {
		out.Seen, out.Upserted, out.Unchanged, out.Deleted = run.Stats.Seen, run.Stats.Upserted, run.Stats.Unchanged, run.Stats.Deleted
	}
	return out, nil
}

// newestConnectionRun is the stored newest run of the connection, or nil.
func newestConnectionRun(ctx context.Context, runs ports.ConnectorRunStore, connection domain.Connection) (*domain.ConnectorRun, error) {
	if runs == nil {
		return nil, nil
	}
	stored, err := runs.ListConnectorRuns(ctx, connection.Provider, unifyRunHistory)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	for index := range stored {
		if stored[index].ConnectionID == connection.ID {
			return &stored[index], nil
		}
	}
	return nil, nil
}

// countProposals counts the stored proposals of the connection by status.
func (a *App) countProposals(ctx context.Context, projectID, connectionID string) (UnifyProposals, error) {
	var out UnifyProposals
	proposals, err := a.deps.Proposals.List(ctx, projectID, ports.ProposalListOptions{ConnectionID: connectionID})
	if err != nil {
		return out, fmt.Errorf("list proposals: %w", err)
	}
	for _, proposal := range proposals {
		switch proposal.StatusOrPending() {
		case domain.ProposalPromoted:
			out.Promoted++
		case domain.ProposalDismissed:
			out.Dismissed++
		case domain.ProposalStale:
			out.Stale++
		default:
			out.Pending++
		}
	}
	return out, nil
}

// unifyVectors reads, for the records of the project whose primary origin
// is the connection, the origin of their current vector in the active space,
// and the space the source reports now. Nothing is embedded or written.
func (a *App) unifyVectors(ctx context.Context, connectionID, projectID string, active domain.VectorSpace,
	reading *SourceSpaceReading) (*UnifyVectors, error) {
	out := &UnifyVectors{SpaceStatus: SourceSpaceUnknown}
	if reading != nil {
		out.SourceSpace, out.SpaceStatus = reading.Space, reading.Status
	}
	kinds := map[string]bool{}
	for _, kind := range a.cfg.Embeddings.EffectiveKinds() {
		kinds[kind] = true
	}
	var keys []ports.VectorKey
	seen := map[string]bool{}
	err := a.projectVectorCandidates(ctx, projectID, kinds, func(doc ports.Document, source *domain.SourceRef, _ domain.Provenance) {
		if source != nil && source.ConnectionID == connectionID && !seen[doc.ID] {
			seen[doc.ID] = true
			keys = append(keys, ports.VectorKey{DocKey: doc.ID, ContentHash: projectDocument(doc).ContentHash})
		}
	})
	if err != nil {
		return nil, err
	}
	origins, err := a.deps.Vectors.Store.Origins(ctx, active, keys)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		out.NotEmbedded = len(keys)
		out.Note = "the sidecar could not be read; every record counted as not embedded"
		return out, nil
	}
	foreign := ports.ForeignVectorOrigin(connectionID)
	for _, key := range keys {
		switch origins[key.DocKey] {
		case foreign:
			out.Reused++
		case "":
			out.NotEmbedded++
		default:
			out.ReEmbedded++
		}
	}
	return out, nil
}

// reportedSourceSpace asks the connection's source for its space, once. It
// returns nil when there is no lookup or the source reads no vectors, and
// the status error when the lookup fails. Without a reading the report
// shows unknown and the digest signal finds its reason without a space read.
func (a *App) reportedSourceSpace(ctx context.Context, connectionID string, active domain.VectorSpace) *SourceSpaceReading {
	lookup := a.deps.Vectors.Sources
	if lookup == nil {
		return nil
	}
	source, ok, err := lookup.VectorSource(ctx, connectionID)
	if err != nil {
		return &SourceSpaceReading{Status: SourceSpaceError}
	}
	if !ok {
		return nil
	}
	space, status, _ := readSourceSpace(ctx, source, active)
	return &SourceSpaceReading{Space: space, Status: status}
}

func unifyTotals(report UnifyReport) UnifyTotals {
	var totals UnifyTotals
	if report.Vectors.Status == UnifyVectorsOn {
		totals.Vectors = &UnifyVectorTotals{}
	}
	for _, entry := range report.Connections {
		totals.Items.Live += entry.Items.Live
		totals.Items.Tombstoned += entry.Items.Tombstoned
		d := entry.Digest
		totals.Digest.Scanned += d.Scanned
		totals.Digest.Duplicates += d.Duplicates
		totals.Digest.NearDuplicates += d.NearDuplicates
		totals.Digest.VectorNearDuplicates += d.VectorNearDuplicates
		totals.Digest.TooShort += d.TooShort
		totals.Digest.Skipped += d.Skipped
		totals.Digest.WouldPropose += d.WouldPropose
		totals.Digest.Truncated = totals.Digest.Truncated || d.Truncated
		p := entry.Proposals
		totals.Proposals.Pending += p.Pending
		totals.Proposals.Promoted += p.Promoted
		totals.Proposals.Dismissed += p.Dismissed
		totals.Proposals.Stale += p.Stale
		if totals.Vectors != nil && entry.Vectors != nil {
			totals.Vectors.Reused += entry.Vectors.Reused
			totals.Vectors.ReEmbedded += entry.Vectors.ReEmbedded
			totals.Vectors.NotEmbedded += entry.Vectors.NotEmbedded
		}
	}
	return totals
}
