package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Embedding sidecar use case: `brain index --vectors` and the agent's
// background pass (spec S3 §6.1-§6.3).

// MaxEmbedTextRunes cuts the text sent for one record (title, newline, body)
// on a rune boundary. 2,000 runes keep a typical record whole. Some runtimes
// refuse an input above the model's window (llama.cpp's server answers HTTP
// 500 to more than 512 tokens) instead of truncating it, so a run shortens
// and retries such a text (see vectorRun.embedOne) down to
// MinEmbedTextRunes.
const MaxEmbedTextRunes = 2000

// MinEmbedTextRunes is the shortest text a run cuts a refused text to.
const MinEmbedTextRunes = 250

// maxShortenAttempts bounds the shorter attempts for one text:
// 2,000 -> 1,000 -> 500 -> 250 runes.
const maxShortenAttempts = 3

// ErrVectorsDisabled is returned while embeddings.enabled is false.
var ErrVectorsDisabled = fmt.Errorf("%w: embeddings are disabled; set embeddings.enabled: true, base_url and model in brain.yaml",
	domain.ErrUnsupported)

// ErrVectorRunBusy is returned when another embedding run holds the lock.
var ErrVectorRunBusy = errors.New("another embedding run is in progress (brain index --vectors or brain agent)")

// VectorDependencies wire the sidecar. All are nil while embeddings are
// disabled, and in server mode.
type VectorDependencies struct {
	// Store is the sidecar index/vectors.db.
	Store ports.VectorIndex
	// Embedder returns the process embedder. Bootstrap builds it on the first
	// successful call and returns the same instance after; a failed build
	// (for example a secret not stored yet) is retried on the next call.
	Embedder func(ctx context.Context) (ports.Embedder, error)
	// Sources finds the VectorSource of a connection; nil disables foreign
	// vector intake (every record is embedded locally).
	Sources ports.VectorSourceLookup
}

// IndexVectorsOptions bounds one run.
type IndexVectorsOptions struct {
	// Limit caps the records processed by this run (0 = all pending).
	Limit int
	// DryRun counts only: no network call, no source call, no file.
	DryRun bool
	// Lock, when set, takes the run lock; it returns ErrVectorRunBusy when
	// another run holds it.
	Lock func() (release func() error, err error)
	// RetryFailed ignores the failure back-off for this run.
	RetryFailed bool
	// Progress is called after each committed batch.
	Progress func(VectorProgress)
}

// VectorProgress is the state after one batch.
type VectorProgress struct {
	Done  int
	Total int
}

// Source space states of IndexVectorsResult.Sources.
const (
	SourceSpaceEqual      = "equal"
	SourceSpaceNormalised = "normalised"
	SourceSpaceDifferent  = "different"
	SourceSpaceUnknown    = "unknown"
	SourceSpaceError      = "error"
)

// SourceSpaceReport is the vector space one connection reported.
type SourceSpaceReport struct {
	ConnectionID string             `json:"connection_id"`
	Space        domain.VectorSpace `json:"space"`
	Status       string             `json:"status"`
}

// IndexVectorsResult reports one run. Counters cover records of the
// configured kinds.
type IndexVectorsResult struct {
	Space   domain.VectorSpace `json:"space"`
	DryRun  bool               `json:"dry_run"`
	Scanned int                `json:"scanned"`
	// Already counts records whose vector is current in the active space.
	Already  int `json:"already"`
	Embedded int `json:"embedded"`
	// Foreign counts vectors taken from a source store.
	Foreign int `json:"foreign"`
	// ReEmbedded counts records of a vector source embedded locally because
	// the space differed or the vector was missing or invalid.
	ReEmbedded int `json:"re_embedded"`
	// Shortened counts embedded and re-embedded records whose vector was made
	// from a text shorter than embedText gives, because the provider refused
	// the longer text (see MinEmbedTextRunes). Such a vector is current.
	Shortened int `json:"shortened"`
	Failed    int `json:"failed"`
	// Held counts quarantined (unreviewed) records left without a vector:
	// their text is never sent to the embedder, and no foreign vector
	// applied. They are embedded by a run after review.
	Held int `json:"held"`
	// BackingOff counts records skipped because their text failed before and
	// the back-off has not passed (see VectorRetryDelay).
	BackingOff int `json:"backing_off"`
	Pruned     int `json:"pruned"`
	// Remaining counts records still without a current vector (held and
	// backing-off records included). It is nil when the run stopped before
	// the active space was known.
	Remaining *int                `json:"remaining,omitempty"`
	Sources   []SourceSpaceReport `json:"sources,omitempty"`
	// Stopped is the embedder error kind that ended the run early.
	Stopped  string   `json:"stopped,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// vectorCandidate is one record of an embeddable kind. The text of a
// quarantined record is never sent to the embedder.
type vectorCandidate struct {
	doc         ports.Document
	hash        string
	source      *domain.SourceRef
	quarantined bool
}

// VectorRetryDelay is the back-off after count consecutive failures of one
// record's text: one hour, doubling, at most a day.
func VectorRetryDelay(count int) time.Duration {
	delay := time.Hour
	for i := 1; i < count && delay < maxVectorRetryDelay; i++ {
		delay *= 2
	}
	return min(delay, maxVectorRetryDelay)
}

const maxVectorRetryDelay = 24 * time.Hour

func (c vectorCandidate) key() ports.VectorKey {
	return ports.VectorKey{DocKey: c.doc.ID, ContentHash: c.hash}
}

// vectorsEnabled reports whether this App may run the sidecar.
func (a *App) vectorsEnabled() error {
	if a.cfg.Mode == config.ModeServer {
		return fmt.Errorf("%w: the embedding sidecar is local-only in server mode", domain.ErrUnsupported)
	}
	if !a.cfg.Embeddings.Enabled || a.deps.Vectors.Store == nil {
		return ErrVectorsDisabled
	}
	if a.deps.Store == nil {
		return fmt.Errorf("%w: brain data store is not available; check data_dir or run brain init", domain.ErrUnsupported)
	}
	return nil
}

// IndexVectors embeds the records of the configured kinds that have no
// current vector in the active space, after taking foreign vectors of
// matching spaces, and prunes vectors of records that are gone. Each batch is
// committed before the next, so a stopped run resumes where it ended. An
// embedder error of kind unavailable, unauthorized, misconfigured or blocked
// stops the run and is returned with the counts so far.
func (a *App) IndexVectors(ctx context.Context, opts IndexVectorsOptions) (IndexVectorsResult, error) {
	result := IndexVectorsResult{DryRun: opts.DryRun}
	if err := a.vectorsEnabled(); err != nil {
		return result, err
	}
	if opts.Limit < 0 {
		return result, domain.NewValidationError("limit", "must not be negative")
	}
	if opts.Lock != nil {
		release, err := opts.Lock()
		if err != nil {
			return result, err
		}
		defer func() { _ = release() }()
	}
	// The sidecar is released after every run, so a file deleted between
	// runs is never held open by a long-lived process.
	defer func() { _ = a.deps.Vectors.Store.Close() }()
	candidates, err := a.vectorCandidates(ctx)
	if err != nil {
		return result, err
	}
	result.Scanned = len(candidates)
	if opts.DryRun {
		return a.dryRunVectors(ctx, result, candidates)
	}
	run := &vectorRun{app: a, store: a.deps.Vectors.Store, result: result, progress: opts.Progress,
		textLimit: MaxEmbedTextRunes}
	if err := run.prune(ctx, candidates); err != nil {
		return run.result, err
	}
	if err := run.start(ctx); err != nil {
		return run.result, err
	}
	pending, err := run.pending(ctx, candidates)
	if err == nil && !opts.RetryFailed {
		pending, err = run.skipBackingOff(ctx, pending)
	}
	if err != nil {
		return run.finish(ctx, candidates, err)
	}
	pending = run.holdWithoutSource(pending)
	if opts.Limit > 0 && len(pending) > opts.Limit {
		pending = pending[:opts.Limit]
	}
	run.total = len(pending)
	local, err := run.intakeForeign(ctx, pending)
	if err == nil {
		err = run.embedLocal(ctx, run.holdQuarantined(local))
	}
	return run.finish(ctx, candidates, err)
}

// dryRunVectors counts pending records without a network or source call and
// without creating the sidecar. The active space is known only when
// embeddings.dim is set or the sidecar holds exactly one space of the model.
func (a *App) dryRunVectors(ctx context.Context, result IndexVectorsResult, candidates []vectorCandidate) (IndexVectorsResult, error) {
	space := a.knownVectorSpace(ctx)
	result.Space = space
	all := len(candidates)
	if space.IsZero() {
		result.Remaining = &all
		result.Warnings = append(result.Warnings, "active space unknown without a probe; every record counted as pending")
		return result, nil
	}
	missing, err := a.deps.Vectors.Store.Missing(ctx, space, vectorKeys(candidates))
	if errors.Is(err, ports.ErrVectorIndexUnreadable) {
		result.Remaining = &all
		result.Warnings = append(result.Warnings, "the sidecar is unreadable; the next run rebuilds it and every record is pending")
		return result, nil
	}
	if err != nil {
		return result, err
	}
	remaining := len(missing)
	result.Already = len(candidates) - remaining
	result.Remaining = &remaining
	return result, nil
}

// knownVectorSpace returns the active space when it is known without a
// network call, else the zero space.
func (a *App) knownVectorSpace(ctx context.Context) domain.VectorSpace {
	cfg := a.cfg.Embeddings
	if cfg.Dim > 0 {
		return domain.VectorSpace{Model: cfg.Model, Dim: cfg.Dim, Metric: domain.VectorMetricCosine, Normalised: true}
	}
	stats, err := a.deps.Vectors.Store.Stats(ctx)
	if err != nil {
		return domain.VectorSpace{}
	}
	var found []domain.VectorSpace
	for _, entry := range stats {
		if entry.Space.Model == cfg.Model && entry.Space.Metric == domain.VectorMetricCosine && entry.Space.Normalised {
			found = append(found, entry.Space)
		}
	}
	if len(found) != 1 {
		return domain.VectorSpace{}
	}
	return found[0]
}

// vectorCandidates lists the records of the configured kinds through the
// projection constructors the lexical index uses, so doc key and content
// hash match the index. A repeated doc key keeps the first record, as the
// index does.
func (a *App) vectorCandidates(ctx context.Context) ([]vectorCandidate, error) {
	kinds := map[string]bool{}
	for _, kind := range a.cfg.Embeddings.EffectiveKinds() {
		kinds[kind] = true
	}
	var out []vectorCandidate
	seen := map[string]bool{}
	add := func(doc ports.Document, source *domain.SourceRef, provenance domain.Provenance) {
		if seen[doc.ID] {
			return
		}
		seen[doc.ID] = true
		out = append(out, vectorCandidate{doc: doc, hash: projectDocument(doc).ContentHash, source: source,
			quarantined: provenance.Quarantined()})
	}
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, project := range projects {
		if err := a.projectVectorCandidates(ctx, project.ID, kinds, add); err != nil {
			return nil, err
		}
	}
	if kinds[domain.TakeawayKind] && a.deps.Takeaways != nil {
		// Only accepted takeaways: proposed, rejected and retired ones carry
		// unreviewed text distilled from session excerpts.
		takeaways, _, err := a.deps.Takeaways.ListTakeaways(ctx, ports.TakeawayFilter{Status: domain.TakeawayAccepted})
		if err != nil {
			return nil, fmt.Errorf("list takeaways: %w", err)
		}
		for _, takeaway := range takeaways {
			add(takeawayDocument(takeaway), nil, domain.Provenance{})
		}
	}
	return out, nil
}

func (a *App) projectVectorCandidates(ctx context.Context, projectID string, kinds map[string]bool,
	add func(ports.Document, *domain.SourceRef, domain.Provenance)) error {
	if kinds["note"] {
		notes, err := a.listNotes(ctx, projectID)
		if err != nil {
			return err
		}
		for _, note := range notes {
			add(noteDocument(note), note.Source, note.Provenance)
		}
	}
	if kinds["decision"] {
		decisions, err := a.listDecisions(ctx, projectID)
		if err != nil {
			return err
		}
		for _, decision := range decisions {
			add(decisionDocument(decision), decision.Source, decision.Provenance)
		}
	}
	if kinds["attempt"] {
		attempts, err := a.listAttempts(ctx, projectID)
		if err != nil {
			return err
		}
		for _, attempt := range attempts {
			add(attemptDocument(attempt), attempt.Source, attempt.Provenance)
		}
	}
	if kinds["handoff"] {
		handoffs, err := a.listHandoffs(ctx, projectID)
		if err != nil {
			return err
		}
		for _, handoff := range handoffs {
			add(handoffDocument(handoff), handoff.Source, handoff.Provenance)
		}
	}
	return nil
}

func vectorKeys(candidates []vectorCandidate) []ports.VectorKey {
	out := make([]ports.VectorKey, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.key()
	}
	return out
}

// embedText is the text embedded for one record: title, newline, body, cut
// to MaxEmbedTextRunes on a rune boundary.
func embedText(doc ports.Document) string {
	text := strings.TrimSpace(strings.TrimSpace(doc.Title) + "\n" + strings.TrimSpace(doc.Body))
	return cutRunes(text, MaxEmbedTextRunes)
}

// cutRunes returns the first limit runes of text, cut on a rune boundary.
func cutRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := 0
	for index := range text {
		if runes == limit {
			return text[:index]
		}
		runes++
	}
	return text
}

// sortedSources returns the reports by connection id.
func sortedSources(reports map[string]SourceSpaceReport) []SourceSpaceReport {
	out := make([]SourceSpaceReport, 0, len(reports))
	for _, report := range reports {
		out = append(out, report)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ConnectionID < out[j].ConnectionID })
	return out
}
