package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// vectorRun is the state of one non-dry IndexVectors run.
type vectorRun struct {
	app      *App
	store    ports.VectorIndex
	embedder ports.Embedder
	space    domain.VectorSpace
	result   IndexVectorsResult
	sources  map[string]SourceSpaceReport
	progress func(VectorProgress)
	total    int
	done     int
	// textLimit is the rune limit of every text this run sends. It starts at
	// MaxEmbedTextRunes and only goes down: from the second text of the run
	// accepted only after shortening on, to the length it was accepted at.
	// One such success may be a transient error, so it does not lower the
	// limit. It is not persisted.
	textLimit int
	// shortenedSuccesses counts the texts of this run accepted only after
	// shortening.
	shortenedSuccesses int
}

// embedJob is one record with the text embedText gives (full) and the text
// to send (text, possibly shorter).
type embedJob struct {
	item localItem
	full string
	text string
}

// shortened reports whether the text sent is shorter than embedText gives.
func (j embedJob) shortened() bool { return len(j.text) < len(j.full) }

// localItem is a record to embed locally; reembed marks a record of a vector
// source whose foreign vector could not be used.
type localItem struct {
	candidate vectorCandidate
	reembed   bool
}

// prune removes vectors of records that are gone (or of kinds no longer
// configured). It runs before any provider call, so a provider that is down
// still lets the sidecar shrink.
func (r *vectorRun) prune(ctx context.Context, candidates []vectorCandidate) error {
	keep := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		keep[candidate.doc.ID] = struct{}{}
	}
	pruned, err := r.store.Prune(ctx, keep)
	r.result.Pruned = pruned
	if err != nil {
		return fmt.Errorf("prune vectors: %w", err)
	}
	return nil
}

// start builds the embedder and learns the active space.
func (r *vectorRun) start(ctx context.Context) error {
	factory := r.app.deps.Vectors.Embedder
	if factory == nil {
		return ErrVectorsDisabled
	}
	embedder, err := factory(ctx)
	if err != nil {
		r.result.Stopped = string(ports.EmbedderErrorKindOf(err))
		return err
	}
	space, err := embedder.Space(ctx)
	if err != nil {
		r.result.Stopped = string(ports.EmbedderErrorKindOf(err))
		return err
	}
	if err := space.Validate(); err != nil {
		return fmt.Errorf("embedder space: %w", err)
	}
	r.embedder, r.space, r.result.Space = embedder, space, space
	return nil
}

// pending returns the candidates without a current vector, in listing order.
func (r *vectorRun) pending(ctx context.Context, candidates []vectorCandidate) ([]vectorCandidate, error) {
	missing, err := r.store.Missing(ctx, r.space, vectorKeys(candidates))
	if err != nil {
		return nil, err
	}
	r.result.Already = len(candidates) - len(missing)
	wanted := make(map[ports.VectorKey]bool, len(missing))
	for _, key := range missing {
		wanted[key] = true
	}
	out := make([]vectorCandidate, 0, len(missing))
	for _, candidate := range candidates {
		if wanted[candidate.key()] {
			out = append(out, candidate)
		}
	}
	return out, nil
}

// skipBackingOff drops the records whose current text failed before and
// whose back-off has not passed. A changed content hash is retried at once.
func (r *vectorRun) skipBackingOff(ctx context.Context, pending []vectorCandidate) ([]vectorCandidate, error) {
	failures, err := r.store.Failures(ctx, r.space)
	if err != nil || len(failures) == 0 {
		return pending, err
	}
	now := r.app.now()
	waiting := make(map[ports.VectorKey]bool, len(failures))
	for _, failure := range failures {
		if now.Before(failure.FailedAt.Add(VectorRetryDelay(failure.Count))) {
			waiting[failure.VectorKey] = true
		}
	}
	out := pending[:0:0]
	for _, candidate := range pending {
		if waiting[candidate.key()] {
			r.result.BackingOff++
			continue
		}
		out = append(out, candidate)
	}
	return out, nil
}

// canTakeForeign reports whether a record may get a vector from its source.
func (r *vectorRun) canTakeForeign(candidate vectorCandidate) bool {
	source := candidate.source
	return r.app.deps.Vectors.Sources != nil && source != nil && source.ConnectionID != "" && source.ExternalID != ""
}

// holdWithoutSource removes the quarantined records that cannot take a
// foreign vector, before the limit applies: their text is not sent.
func (r *vectorRun) holdWithoutSource(pending []vectorCandidate) []vectorCandidate {
	out := pending[:0:0]
	for _, candidate := range pending {
		if candidate.quarantined && !r.canTakeForeign(candidate) {
			r.result.Held++
			continue
		}
		out = append(out, candidate)
	}
	return out
}

// holdQuarantined removes the quarantined records whose foreign vector did
// not apply: their text is not sent until they are reviewed.
func (r *vectorRun) holdQuarantined(items []localItem) []localItem {
	out := items[:0:0]
	for _, item := range items {
		if item.candidate.quarantined {
			r.result.Held++
			r.done++
			continue
		}
		out = append(out, item)
	}
	return out
}

// finish sets Remaining, the source reports and returns err. Remaining stays
// nil when the active space never became known.
func (r *vectorRun) finish(ctx context.Context, candidates []vectorCandidate, err error) (IndexVectorsResult, error) {
	r.result.Sources = sortedSources(r.sources)
	if !r.space.IsZero() {
		if missing, missErr := r.store.Missing(ctx, r.space, vectorKeys(candidates)); missErr == nil {
			remaining := len(missing)
			r.result.Remaining = &remaining
		}
	}
	return r.result, err
}

func (r *vectorRun) report() {
	if r.progress != nil {
		r.progress(VectorProgress{Done: r.done, Total: r.total})
	}
}

func (r *vectorRun) warn(format string, args ...any) {
	r.result.Warnings = append(r.result.Warnings, fmt.Sprintf(format, args...))
}

// intakeForeign stores the foreign vectors of records whose primary origin
// belongs to a connection with a VectorSource of a usable space, and returns
// every other pending record for local embedding. A source that fails only
// moves its records to local embedding.
func (r *vectorRun) intakeForeign(ctx context.Context, pending []vectorCandidate) ([]localItem, error) {
	r.sources = map[string]SourceSpaceReport{}
	byConnection := map[string][]vectorCandidate{}
	var local []localItem
	lookup := r.app.deps.Vectors.Sources
	for _, candidate := range pending {
		if !r.canTakeForeign(candidate) {
			local = append(local, localItem{candidate: candidate})
			continue
		}
		byConnection[candidate.source.ConnectionID] = append(byConnection[candidate.source.ConnectionID], candidate)
	}
	for _, connectionID := range slices.Sorted(maps.Keys(byConnection)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rest, err := r.intakeConnection(ctx, lookup, connectionID, byConnection[connectionID])
		if err != nil {
			return nil, err
		}
		local = append(local, rest...)
	}
	return local, nil
}

// intakeConnection handles the records of one connection. It returns the
// records to embed locally; only a store failure or cancellation is an error.
func (r *vectorRun) intakeConnection(ctx context.Context, lookup ports.VectorSourceLookup, connectionID string,
	records []vectorCandidate) ([]localItem, error) {
	source, ok, err := lookup.VectorSource(ctx, connectionID)
	if err != nil {
		r.warn("connection %s: vector source unavailable", connectionID)
	}
	if err != nil || !ok {
		return asLocal(records, false), nil
	}
	sourceSpace, accepted := r.sourceSpace(ctx, connectionID, source)
	if !accepted {
		return asLocal(records, true), nil
	}
	var local []localItem
	for start := 0; start < len(records); start += ports.MaxVectorBatch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch := records[start:min(start+ports.MaxVectorBatch, len(records))]
		rows, rest, err := r.fetchForeign(ctx, connectionID, source, sourceSpace, batch)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			r.warn("connection %s: reading vectors failed", connectionID)
			local = append(local, asLocal(records[start:], true)...)
			return local, nil
		}
		if err := r.store.Upsert(ctx, r.space, rows); err != nil {
			return nil, fmt.Errorf("store vectors: %w", err)
		}
		r.result.Foreign += len(rows)
		r.done += len(rows)
		r.report()
		local = append(local, rest...)
	}
	return local, nil
}

// sourceSpace records the space of one source and reports whether its
// vectors may be used: an equal space, or one that differs only by
// normalised false under cosine (normalised on intake).
func (r *vectorRun) sourceSpace(ctx context.Context, connectionID string, source ports.VectorSource) (domain.VectorSpace, bool) {
	space, status, accepted := readSourceSpace(ctx, source, r.space)
	if status == SourceSpaceError {
		r.warn("connection %s: vector space could not be determined", connectionID)
	}
	r.sources[connectionID] = SourceSpaceReport{ConnectionID: connectionID, Space: space, Status: status}
	return space, accepted
}

// fetchForeign reads one batch of vectors and returns the rows to store and
// the records without a usable vector.
func (r *vectorRun) fetchForeign(ctx context.Context, connectionID string, source ports.VectorSource,
	sourceSpace domain.VectorSpace, batch []vectorCandidate) ([]ports.VectorRow, []localItem, error) {
	ids := make([]string, 0, len(batch))
	seen := map[string]bool{}
	for _, candidate := range batch {
		if id := candidate.source.ExternalID; !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	byID, err := readForeignVectors(ctx, source, sourceSpace, ids)
	if err != nil {
		return nil, nil, err
	}
	var rows []ports.VectorRow
	var rest []localItem
	for _, candidate := range batch {
		values, ok := byID[candidate.source.ExternalID]
		if !ok {
			rest = append(rest, localItem{candidate: candidate, reembed: true})
			continue
		}
		rows = append(rows, vectorRow(candidate, values, ports.ForeignVectorOrigin(connectionID)))
	}
	return rows, rest, nil
}

// embedLocal embeds items in batches of embeddings.batch. A refused or
// unreadable batch, or one answered with HTTP 500, is retried one record at
// a time (see embedOne); any other stopping error ends the run.
func (r *vectorRun) embedLocal(ctx context.Context, items []localItem) error {
	size := r.app.cfg.Embeddings.EffectiveBatch()
	for start := 0; start < len(items); start += size {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := items[start:min(start+size, len(items))]
		if err := r.embedBatch(ctx, batch); err != nil {
			return err
		}
		r.report()
	}
	return nil
}

func (r *vectorRun) embedBatch(ctx context.Context, batch []localItem) error {
	jobs := r.jobs(batch)
	if len(jobs) == 1 {
		return r.embedOne(ctx, jobs[0])
	}
	if len(jobs) == 0 {
		return nil
	}
	texts := make([]string, len(jobs))
	for i, job := range jobs {
		texts[i] = job.text
	}
	vectors, err := r.embedder.Embed(ctx, texts)
	if err == nil {
		return r.storeRows(ctx, jobs, vectors)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if !oneByOne(err) {
		return r.stopping(ctx, err)
	}
	for _, job := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.embedOne(ctx, job); err != nil {
			return err
		}
	}
	return nil
}

// jobs builds the texts of one batch, cut to the run's text limit. A record
// with empty text counts as failed and is not sent.
func (r *vectorRun) jobs(batch []localItem) []embedJob {
	jobs := make([]embedJob, 0, len(batch))
	for _, item := range batch {
		full := embedText(item.candidate.doc)
		if full == "" {
			r.result.Failed++
			r.done++
			continue
		}
		jobs = append(jobs, embedJob{item: item, full: full, text: cutRunes(full, r.textLimit)})
	}
	return jobs
}

// embedOne embeds one record. A text the provider refuses (kind refused, or
// HTTP 500, which llama.cpp's server answers to an input above the model's
// window) is retried at half its rune length, at most maxShortenAttempts
// times and never below MinEmbedTextRunes. From the second text of the run
// accepted after shortening on, the accepted length lowers the run's text
// limit (see learnLimit). When the last attempt fails, a refused or
// unreadable record is recorded as failed and every other error stops the
// run.
func (r *vectorRun) embedOne(ctx context.Context, job embedJob) error {
	job.text = cutRunes(job.text, r.textLimit)
	for attempt := 0; ; attempt++ {
		vectors, err := r.embedder.Embed(ctx, []string{job.text})
		if err == nil {
			if attempt > 0 {
				r.learnLimit(utf8.RuneCountInString(job.text))
			}
			return r.storeRows(ctx, []embedJob{job}, vectors)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		shorter, ok := shorterText(job.text, err)
		if !ok || attempt == maxShortenAttempts {
			if stopErr := r.stopping(ctx, err); stopErr != nil {
				return stopErr
			}
			return r.recordFailure(ctx, job.item)
		}
		job.text = shorter
	}
}

// learnLimit records a text accepted only after shortening to runes. The
// first such success of a run may follow a transient error and leaves the
// limit; every later one lowers it to runes.
func (r *vectorRun) learnLimit(runes int) {
	r.shortenedSuccesses++
	if r.shortenedSuccesses >= 2 {
		r.textLimit = min(r.textLimit, runes)
	}
}

// serverErrorStatus is the HTTP status llama.cpp's server answers to an
// input above the model's window.
const serverErrorStatus = 500

// windowRefusal reports whether err may mean "the text is too long": kind
// refused (any status) or kind unavailable with HTTP 500 exactly. No
// response, 408, 429, 502, 503 and 504 are not.
func windowRefusal(err error) bool {
	var embedErr *ports.EmbedderError
	if !errors.As(err, &embedErr) {
		return false
	}
	return embedErr.Kind == ports.EmbedderRefused ||
		(embedErr.Kind == ports.EmbedderUnavailable && embedErr.Status == serverErrorStatus)
}

// oneByOne reports whether a failed batch is retried one record at a time.
func oneByOne(err error) bool {
	return windowRefusal(err) || ports.EmbedderErrorKindOf(err) == ports.EmbedderBadResponse
}

// shorterText returns text cut to half its rune length, never below
// MinEmbedTextRunes, when err may mean the text is too long and text is
// longer than MinEmbedTextRunes.
func shorterText(text string, err error) (string, bool) {
	runes := utf8.RuneCountInString(text)
	if runes <= MinEmbedTextRunes || !windowRefusal(err) {
		return "", false
	}
	return cutRunes(text, max(runes/2, MinEmbedTextRunes)), true
}

// recordFailure counts one refused or unreadable record and stores the
// failure, so the record backs off instead of costing a request every pass.
func (r *vectorRun) recordFailure(ctx context.Context, item localItem) error {
	r.result.Failed++
	r.done++
	if err := r.store.RecordFailure(ctx, r.space, item.candidate.key(), r.app.now()); err != nil {
		return fmt.Errorf("store vector failure: %w", err)
	}
	return nil
}

// stopping returns err when it ends the run (cancellation or a kind other
// than refused and bad_response) and records the kind; nil means "skip".
func (r *vectorRun) stopping(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	kind := ports.EmbedderErrorKindOf(err)
	if kind == ports.EmbedderRefused || kind == ports.EmbedderBadResponse {
		return nil
	}
	if kind == "" {
		kind = ports.EmbedderUnavailable
	}
	r.result.Stopped = string(kind)
	return err
}

// storeRows writes one embedded batch in one transaction.
func (r *vectorRun) storeRows(ctx context.Context, jobs []embedJob, vectors [][]float32) error {
	if len(vectors) != len(jobs) {
		return &ports.EmbedderError{Kind: ports.EmbedderBadResponse, Message: "embedder returned another number of vectors"}
	}
	rows := make([]ports.VectorRow, len(jobs))
	for i, job := range jobs {
		rows[i] = vectorRow(job.item.candidate, vectors[i], ports.VectorOriginEmbedded)
	}
	if err := r.store.Upsert(ctx, r.space, rows); err != nil {
		return fmt.Errorf("store vectors: %w", err)
	}
	for _, job := range jobs {
		if job.item.reembed {
			r.result.ReEmbedded++
		} else {
			r.result.Embedded++
		}
		if job.shortened() {
			r.result.Shortened++
		}
	}
	r.done += len(jobs)
	return nil
}

func vectorRow(candidate vectorCandidate, values []float32, origin string) ports.VectorRow {
	return ports.VectorRow{VectorKey: candidate.key(), ProjectID: candidate.doc.ProjectID, Kind: candidate.doc.Kind,
		Values: values, Origin: origin}
}

func asLocal(records []vectorCandidate, reembed bool) []localItem {
	out := make([]localItem, len(records))
	for i, candidate := range records {
		out[i] = localItem{candidate: candidate, reembed: reembed}
	}
	return out
}

// unitVector scales values to unit length; a zero or non-finite length is
// refused.
func unitVector(values []float32) ([]float32, bool) {
	var sum float64
	for _, value := range values {
		sum += float64(value) * float64(value)
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsInf(norm, 0) || math.IsNaN(norm) {
		return nil, false
	}
	out := make([]float32, len(values))
	for i, value := range values {
		out[i] = float32(float64(value) / norm)
	}
	return out, true
}
