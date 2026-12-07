package dataset

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// DefaultValidationPercent is the validation share the spec recommends.
const DefaultValidationPercent = 10

// Budgets of one build. Zero options take these defaults.
const (
	// DefaultMaxExamples caps how many examples a recipe may emit.
	DefaultMaxExamples = 1_000_000
	// DefaultMaxBytes caps the scrubbed text a build holds in memory.
	DefaultMaxBytes = 1 << 30
)

// minLeakRunes is the shortest source text the rejected-role check looks for:
// shorter texts ("ok", a one-word title) appear by chance.
const minLeakRunes = 12

var (
	// ErrNoWriter is returned by a build that is not a dry run and has no
	// Writer.
	ErrNoWriter = errors.New("dataset: no output writer")
	// ErrBudget is returned when a build exceeds MaxExamples or MaxBytes.
	ErrBudget = errors.New("dataset: build budget exceeded")
	// ErrSplitImbalance is returned when SplitPolicy.Fail is set and the
	// split breaks its thresholds.
	ErrSplitImbalance = errors.New("dataset: split imbalance")
)

// BuildOptions configure one build. The surface (CLI, server) resolves the
// defaults and passes explicit values: the core takes them as given.
type BuildOptions struct {
	Recipe string
	// Format empty is the first format of the recipe's shape: chat for
	// instruction and conversation, dpo for preference, triplets for triplet.
	Format  domain.DatasetFormat
	Filter  domain.DatasetFilter
	Consent Consent
	Seed    int64
	// ValidationPercent is 0..100; zero puts every example in train.
	ValidationPercent int
	// Scrub configures the scrubber; Scrub.Strict is the dataset strict mode
	// (default on a server). Host and user names the snapshot knows are added.
	Scrub   scrub.Options
	Quality Quality
	Split   SplitPolicy
	// MaxExamples and MaxBytes bound the build (zero: the defaults); past
	// either the build fails with ErrBudget.
	MaxExamples  int
	MaxBytes     int64
	KeepRejected bool
	// DryRun counts and scrubs without writing anything.
	DryRun        bool
	EngineVersion string
	// CreatedAt is written to the manifest when non-zero.
	CreatedAt time.Time
	// Events reads session event logs for recipes that need them.
	Events EventReader
}

// Result is the outcome of a build.
type Result struct {
	Manifest    Manifest
	ScrubReport scrub.Report
}

// Build runs one recipe over a snapshot of src and writes the dataset through
// out (nil for a dry run). It reads src through list methods only.
//
// Memory: the snapshot and the scrubbed examples that pass the per-example
// rules are held until the end, because the files are sorted by id, the split
// joins groups across examples and near-duplicates are compared across the
// whole set. The text held is capped by MaxBytes; the files are streamed
// line by line. Rejected examples keep their text only with KeepRejected.
//
// When out implements Committer, a failed build calls Abort and a successful
// one Commit, so nothing half-written is published.
func Build(ctx context.Context, src RecordSource, registry *Registry, out Writer, opts BuildOptions) (Result, error) {
	recipe, format, quality, err := prepare(registry, out, &opts)
	if err != nil {
		return Result{}, err
	}
	snap, err := ReadSnapshot(ctx, src, SnapshotOptions{Filter: opts.Filter, Consent: opts.Consent, Events: opts.Events})
	if err != nil {
		return Result{}, err
	}
	run := newRun(recipe, snap, quality, opts)
	if err := recipe.Build(ctx, snap, run.emit(ctx)); err != nil {
		return Result{}, fmt.Errorf("dataset: recipe %s: %w", recipe.Name(), err)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	run.dedupe()
	run.split(opts.Seed, opts.ValidationPercent)
	m := run.manifest(opts, format, snap)
	report := run.scrubbers.report()
	m.Scrub = summarize(report)
	if opts.Split.Fail && len(m.Warnings) > 0 {
		return Result{}, fmt.Errorf("%w: %s", ErrSplitImbalance, strings.Join(m.Warnings, "; "))
	}
	if opts.DryRun {
		m.DryRun = true
		return Result{Manifest: m, ScrubReport: report}, nil
	}
	if err := run.write(out, format, &m, report, recipe.Info()); err != nil {
		if c, ok := out.(Committer); ok {
			_ = c.Abort()
		}
		return Result{}, err
	}
	if c, ok := out.(Committer); ok {
		if err := c.Commit(); err != nil {
			_ = c.Abort()
			return Result{}, fmt.Errorf("dataset: publish: %w", err)
		}
	}
	return Result{Manifest: m, ScrubReport: report}, nil
}

func prepare(registry *Registry, out Writer, opts *BuildOptions) (Recipe, domain.DatasetFormat, Quality, error) {
	recipe, err := registry.Get(opts.Recipe)
	if err != nil {
		return nil, "", Quality{}, err
	}
	format := opts.Format
	if format == "" {
		format = domain.DatasetFormatsFor(recipe.Shape())[0]
	}
	if !format.Valid() {
		return nil, "", Quality{}, domain.NewValidationError("dataset.format", fmt.Sprintf("unknown format %q", format))
	}
	if !format.Supports(recipe.Shape()) {
		return nil, "", Quality{}, domain.NewValidationError("dataset.format",
			fmt.Sprintf("format %s cannot render %s examples of recipe %s (use %v)", format, recipe.Shape(), recipe.Name(), domain.DatasetFormatsFor(recipe.Shape())))
	}
	if opts.ValidationPercent < 0 || opts.ValidationPercent > 100 {
		return nil, "", Quality{}, domain.NewValidationError("dataset.validationPercent", "must be between 0 and 100")
	}
	if opts.MaxExamples < 0 || opts.MaxBytes < 0 {
		return nil, "", Quality{}, domain.NewValidationError("dataset.budget", "maxExamples and maxBytes must not be negative")
	}
	if opts.MaxExamples == 0 {
		opts.MaxExamples = DefaultMaxExamples
	}
	if opts.MaxBytes == 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	opts.Split = opts.Split.withDefaults()
	quality := opts.Quality.withDefaults()
	if err := quality.validate(); err != nil {
		return nil, "", Quality{}, err
	}
	if out == nil && !opts.DryRun {
		return nil, "", Quality{}, ErrNoWriter
	}
	opts.Filter = opts.Filter.Normalized()
	return recipe, format, quality, nil
}

// item is one example that passed the per-example rules.
type item struct {
	id      string
	example domain.DatasetExample
	groups  []string
	// negatives holds the group keys of each negative source, in the order
	// of example.Negatives.
	negatives [][]string
	weight    float64
	hash      string
	sim       uint64
	simOK     bool
	language  string
	tokens    int
	split     domain.DatasetSplit
	group     string
}

// rejection is one dropped example. example is nil when its text must not be
// written anywhere (a strict scrub refusal, a pair-only source) or when
// rejected examples are not kept.
type rejection struct {
	id          string
	rule        string
	field       string
	duplicateOf string
	example     *domain.DatasetExample
}

type run struct {
	recipe       Recipe
	seed         int64
	snap         *Snapshot
	quality      Quality
	scrubbers    *scrubbers
	keepRejected bool
	maxExamples  int
	maxBytes     int64

	seen           map[string]bool
	emitted        int
	candidates     int
	heldBytes      int64
	strictExamples int
	droppedNeg     int
	items          []*item
	kept           []*item
	rejected       []rejection
}

func newRun(recipe Recipe, snap *Snapshot, quality Quality, opts BuildOptions) *run {
	scrubOpts := opts.Scrub
	scrubOpts.KnownHosts = append(append([]string(nil), opts.Scrub.KnownHosts...), snap.knownHosts...)
	scrubOpts.KnownUsers = append(append([]string(nil), opts.Scrub.KnownUsers...), snap.knownUsers...)
	return &run{recipe: recipe, snap: snap, quality: quality, scrubbers: newScrubbers(scrubOpts),
		seed: opts.Seed, keepRejected: opts.KeepRejected, maxExamples: opts.MaxExamples, maxBytes: opts.MaxBytes,
		seen: map[string]bool{}}
}

func (r *run) emit(ctx context.Context) Emit {
	return func(ex domain.DatasetExample) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		index := r.emitted
		r.emitted++
		if r.emitted > r.maxExamples {
			return fmt.Errorf("%w: the recipe emitted more than %d examples", ErrBudget, r.maxExamples)
		}
		return r.accept(index, ex)
	}
}

func (r *run) contractError(index int, reason string, src *domain.DatasetSourceRef) error {
	return &RecipeError{Recipe: r.recipe.Name(), Index: index, Reason: reason, Source: src}
}

// accept checks the contract, scrubs the example and applies the
// per-example rules. The raw example is not kept.
func (r *run) accept(index int, ex domain.DatasetExample) error {
	name := r.recipe.Name()
	pairOnly, strict, err := r.checkSources(index, ex)
	if err != nil {
		return err
	}
	if reason := checkShape(ex, r.recipe.Shape()); reason != "" {
		return r.contractError(index, reason, nil)
	}
	if math.IsNaN(ex.Weight) || math.IsInf(ex.Weight, 0) {
		return r.contractError(index, "the weight is not a finite number", nil)
	}
	if err := r.checkRejectedText(index, ex); err != nil {
		return err
	}
	id := domain.DatasetExampleID(name, variantKey(r.seed, ex.Variant), ex.Sources)
	if r.seen[id] {
		return r.contractError(index, "two examples have the same sources and variant", nil)
	}
	r.seen[id] = true
	r.candidates++
	if pairOnly {
		r.rejected = append(r.rejected, rejection{id: id, rule: RulePairOnlySource})
		return nil
	}
	if strict && !r.scrubbers.mode {
		r.strictExamples++
	}
	clean, refused := scrubExample(r.scrubbers.pick(strict), name, ex)
	if refused {
		r.rejected = append(r.rejected, rejection{id: id, rule: RuleScrubRefused})
		return nil
	}
	fields := contentFields(clean, r.recipe.Shape())
	if rule, field := lengthRule(fields, r.recipe.Shape(), r.quality); rule != "" {
		r.rejectText(rejection{id: id, rule: rule, field: field}, clean)
		return nil
	}
	if sameScrubbedAnswers(clean, r.recipe.Shape()) {
		r.rejectText(rejection{id: id, rule: RuleSameTextScrubbed, field: "rejected"}, clean)
		return nil
	}
	values := valueText(fields)
	if err := r.hold(int64(len(values))); err != nil {
		return err
	}
	it := &item{id: id, example: clean, groups: r.groupsOf(ex, id), negatives: r.negativeGroups(ex),
		weight: ex.EffectiveWeight(), hash: contentHash(contentText(fields)), language: languageOf(values), tokens: approxTokens(values)}
	it.sim, it.simOK = simhash(values)
	r.items = append(r.items, it)
	return nil
}

// hold accounts for text kept in memory and enforces MaxBytes.
func (r *run) hold(n int64) error {
	r.heldBytes += n
	if r.heldBytes > r.maxBytes {
		return fmt.Errorf("%w: the examples hold more than %d bytes of text", ErrBudget, r.maxBytes)
	}
	return nil
}

// rejectText records a rejection that may keep its scrubbed text.
func (r *run) rejectText(rej rejection, ex domain.DatasetExample) {
	if r.keepRejected {
		rej.example = &ex
	}
	r.rejected = append(r.rejected, rej)
}

// checkSources enforces that every source is in the snapshot (filters and
// consent allowed it), that roles fit the shape, reports a pair-only record
// used other than as the rejected side, and whether a source forces strict
// scrubbing.
func (r *run) checkSources(index int, ex domain.DatasetExample) (pairOnly, strict bool, err error) {
	shape := r.recipe.Shape()
	if len(ex.Sources) == 0 {
		return false, false, r.contractError(index, "the example names no source", nil)
	}
	negatives := 0
	for i := range ex.Sources {
		src := ex.Sources[i]
		switch src.Role {
		case domain.DatasetSourcePrimary:
		case domain.DatasetSourceRejected:
			if shape != domain.DatasetShapePreference {
				return false, false, r.contractError(index, "the rejected role is legal only in a preference example", &src)
			}
		case domain.DatasetSourceNegative:
			if shape != domain.DatasetShapeTriplet {
				return false, false, r.contractError(index, "the negative role is legal only in a triplet example", &src)
			}
			negatives++
		default:
			return false, false, r.contractError(index, fmt.Sprintf("source %d has an unknown role", i), &src)
		}
		if !r.snap.Contains(src) {
			return false, false, r.contractError(index, fmt.Sprintf("source %d is not in the snapshot", i), &src)
		}
		if src.Role != domain.DatasetSourceRejected && r.snap.PairOnly(src) {
			pairOnly = true
		}
		strict = strict || r.snap.strict(src)
	}
	if shape == domain.DatasetShapeTriplet && negatives != len(ex.Negatives) {
		return false, false, r.contractError(index, "a triplet needs one negative source per negative, in order", nil)
	}
	return pairOnly, strict, nil
}

// checkRejectedText refuses an example in which the text of a rejected-role
// source appears outside Rejected: the record may be admitted only as the
// rejected side of a pair, so its words must not become a prompt or an
// answer. A rejected text contained in a text of a non-rejected source of the
// same example reveals nothing new and is allowed: that source's text may
// appear anywhere.
func (r *run) checkRejectedText(index int, ex domain.DatasetExample) error {
	var primary []string
	for _, src := range ex.Sources {
		if src.Role != domain.DatasetSourceRejected {
			primary = append(primary, r.snap.texts(src)...)
		}
	}
	var outside []string
	for _, f := range contentFields(ex, r.recipe.Shape()) {
		if f.name != "rejected" {
			outside = append(outside, normalizeNewlines(f.value))
		}
	}
	for _, v := range ex.Meta {
		outside = append(outside, normalizeNewlines(v))
	}
	for i := range ex.Sources {
		src := ex.Sources[i]
		if src.Role != domain.DatasetSourceRejected {
			continue
		}
		for _, text := range r.snap.texts(src) {
			text = strings.TrimSpace(text)
			if utf8.RuneCountInString(text) < minLeakRunes || containedIn(text, primary) {
				continue
			}
			for _, field := range outside {
				if strings.Contains(field, text) {
					return r.contractError(index, fmt.Sprintf("text of rejected source %d appears outside the rejected field", i), &src)
				}
			}
		}
	}
	return nil
}

// containedIn reports whether text is a substring of one of texts.
func containedIn(text string, texts []string) bool {
	for _, t := range texts {
		if strings.Contains(t, text) {
			return true
		}
	}
	return false
}

// groupsOf collects the split keys of the primary and rejected sources and
// the recipe's own keys. Negatives do not join the group. An example without
// any key falls back to its id.
func (r *run) groupsOf(ex domain.DatasetExample, id string) []string {
	var groups []string
	for _, src := range ex.Sources {
		if src.Role == domain.DatasetSourceNegative {
			continue
		}
		groups = append(groups, r.snap.GroupKeys(src)...)
	}
	for _, key := range ex.GroupKeys {
		if key != "" {
			groups = append(groups, "recipe:"+key)
		}
	}
	groups = sortedUnique(groups)
	if len(groups) == 0 {
		groups = []string{"example:" + id}
	}
	return groups
}

func (r *run) negativeGroups(ex domain.DatasetExample) [][]string {
	var out [][]string
	for _, src := range ex.Sources {
		if src.Role == domain.DatasetSourceNegative {
			out = append(out, r.snap.GroupKeys(src))
		}
	}
	return out
}

// dedupe drops exact and near duplicates, keeping the higher-weight example
// (the smaller id on a tie), and leaves the kept items sorted by id.
func (r *run) dedupe() {
	order := append([]*item(nil), r.items...)
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].weight != order[j].weight {
			return order[i].weight > order[j].weight
		}
		return order[i].id < order[j].id
	})
	exact := map[string]string{}
	var near *nearIndex
	if r.quality.NearDuplicateDistance >= 0 {
		near = newNearIndex(r.quality.NearDuplicateDistance)
	}
	for _, it := range order {
		if first, dup := exact[it.hash]; dup {
			r.rejectText(rejection{id: it.id, rule: RuleDuplicate, duplicateOf: first}, it.example)
			continue
		}
		if near != nil && it.simOK {
			if first := near.find(it.sim); first != "" {
				r.rejectText(rejection{id: it.id, rule: RuleNearDuplicate, duplicateOf: first}, it.example)
				continue
			}
			near.add(it.sim, it.id)
		}
		exact[it.hash] = it.id
		r.kept = append(r.kept, it)
	}
	sort.Slice(r.kept, func(i, j int) bool { return r.kept[i].id < r.kept[j].id })
	r.items = nil
}

// unionFind joins group keys; the root of a component is its smallest key.
type unionFind map[string]string

func (u unionFind) find(k string) string {
	p, ok := u[k]
	if !ok || p == k {
		u[k] = k
		return k
	}
	root := u.find(p)
	u[k] = root
	return root
}

func (u unionFind) union(a, b string) {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return
	}
	if rb < ra {
		ra, rb = rb, ra
	}
	u[rb] = ra
}

// split joins the groups of the kept examples (examples sharing any key form
// one component, named by its smallest key), assigns every component to a
// split by DatasetSplitFor, and drops each retrieval negative whose own
// group is a component of the other split.
func (r *run) split(seed int64, validationPercent int) {
	uf := unionFind{}
	for _, it := range r.kept {
		for _, key := range it.groups[1:] {
			uf.union(it.groups[0], key)
		}
	}
	for _, it := range r.kept {
		it.group = uf.find(it.groups[0])
		it.split = domain.DatasetSplitFor(seed, it.group, validationPercent)
	}
	for _, it := range r.kept {
		r.dropCrossNegatives(it, uf, seed, validationPercent)
		meta := make(map[string]string, len(it.example.Meta)+5)
		for k, v := range it.example.Meta {
			meta[k] = v
		}
		meta["id"] = it.id
		meta["group"] = domain.DatasetGroupHash(seed, it.group)
		meta["recipe"] = r.recipe.Name()
		meta["language"] = it.language
		meta["tokens"] = fmt.Sprint(it.tokens)
		it.example.Meta = meta
	}
}

// dropCrossNegatives removes the negatives of it whose record belongs to a
// component of the other split, so a train negative is never a validation
// positive (and the reverse). A negative that is no example's positive stays.
func (r *run) dropCrossNegatives(it *item, uf unionFind, seed int64, validationPercent int) {
	if len(it.negatives) == 0 {
		return
	}
	var kept []string
	for i, keys := range it.negatives {
		cross := false
		for _, key := range keys {
			if _, known := uf[key]; !known {
				continue
			}
			if domain.DatasetSplitFor(seed, uf.find(key), validationPercent) != it.split {
				cross = true
				break
			}
		}
		if cross {
			r.droppedNeg++
			continue
		}
		kept = append(kept, it.example.Negatives[i])
	}
	if kept == nil {
		kept = []string{}
	}
	it.example.Negatives = kept
	it.tokens = approxTokens(valueText(contentFields(it.example, r.recipe.Shape())))
}

func (r *run) manifest(opts BuildOptions, format domain.DatasetFormat, snap *Snapshot) Manifest {
	m := Manifest{
		Format:        ManifestFormat,
		FormatVersion: ManifestVersion,
		Recipe:        ManifestRecipe{Name: r.recipe.Name(), Version: r.recipe.Version(), Shape: r.recipe.Shape()},
		OutputFormat:  format, EngineVersion: opts.EngineVersion, SourceRevision: snap.Revision,
		Seed: opts.Seed, ValidationPercent: opts.ValidationPercent, Filters: opts.Filter,
		Consent: ManifestConsent{Basis: opts.Consent.Basis, Projects: projectIDs(snap),
			Subjects: sortedUnique(opts.Consent.Subjects), RecordPolicy: opts.Consent.AllowRecord != nil},
		Selection: snap.Stats, Quality: r.quality, KeepRejected: opts.KeepRejected,
		Files: []FileEntry{}, Warnings: []string{},
	}
	if !opts.CreatedAt.IsZero() {
		m.CreatedAt = opts.CreatedAt.UTC().Format(time.RFC3339)
	}
	c := newCounts()
	c.Candidates = r.candidates
	c.Examples = len(r.kept)
	c.Rejected = len(r.rejected)
	c.DroppedNegatives = r.droppedNeg
	c.StrictExamples = r.strictExamples
	if skipped := snap.Skipped(); len(skipped) > 0 {
		c.Skipped = skipped
	}
	for _, rej := range r.rejected {
		c.RejectedByRule[rej.rule]++
	}
	groups := map[domain.DatasetSplit]map[string]bool{domain.DatasetSplitTrain: {}, domain.DatasetSplitValidation: {}}
	sizes := map[string]int{}
	for _, it := range r.kept {
		c.Languages[it.language]++
		c.Tokens.Total += it.tokens
		groups[it.split][it.group] = true
		sizes[it.group]++
		if it.split == domain.DatasetSplitValidation {
			c.Validation++
			c.Tokens.Validation += it.tokens
		} else {
			c.Train++
			c.Tokens.Train += it.tokens
		}
	}
	c.TrainGroups = len(groups[domain.DatasetSplitTrain])
	c.ValidGroups = len(groups[domain.DatasetSplitValidation])
	m.Counts = c
	m.Split, m.Warnings = splitStats(c, sizes, opts.ValidationPercent, opts.Split)
	return m
}

func projectIDs(snap *Snapshot) []string {
	ids := make([]string, len(snap.Projects))
	for i, p := range snap.Projects {
		ids[i] = p.ID
	}
	return ids
}

// write streams the data files, then the scrub report, the card and the
// manifest, recording the hash of each file before the manifest.
func (r *run) write(out Writer, format domain.DatasetFormat, m *Manifest, report scrub.Report, info RecipeInfo) error {
	shape := r.recipe.Shape()
	for _, split := range []struct {
		path  string
		split domain.DatasetSplit
	}{{PathTrain, domain.DatasetSplitTrain}, {PathValidation, domain.DatasetSplitValidation}} {
		entry, err := writeFile(out, split.path, func(w io.Writer) error {
			for _, it := range r.kept {
				if it.split != split.split {
					continue
				}
				line, err := renderLine(format, shape, it.example)
				if err != nil {
					return err
				}
				if _, err := w.Write(line); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		m.Files = append(m.Files, entry)
	}
	if m.KeepRejected {
		entry, err := writeFile(out, PathRejected, func(w io.Writer) error { return r.writeRejected(w, format, shape) })
		if err != nil {
			return err
		}
		m.Files = append(m.Files, entry)
	}
	reportDoc, err := encodeDocument(report)
	if err != nil {
		return err
	}
	entry, err := writeFile(out, PathScrubReport, func(w io.Writer) error { _, err := w.Write(reportDoc); return err })
	if err != nil {
		return err
	}
	m.Files = append(m.Files, entry)
	entry, err = writeFile(out, PathCard, func(w io.Writer) error { return renderCard(w, *m, info) })
	if err != nil {
		return err
	}
	m.Files = append(m.Files, entry)
	doc, err := encodeDocument(m)
	if err != nil {
		return err
	}
	_, err = writeFile(out, PathManifest, func(w io.Writer) error { _, err := w.Write(doc); return err })
	return err
}

// rejectedLine is one line of data/rejected.jsonl. Example is the rendered
// line of the example, absent when its text must not be written.
type rejectedLine struct {
	ID          string `json:"id"`
	Rule        string `json:"rule"`
	Field       string `json:"field,omitempty"`
	DuplicateOf string `json:"duplicateOf,omitempty"`
	Example     any    `json:"example,omitempty"`
}

func (r *run) writeRejected(w io.Writer, format domain.DatasetFormat, shape domain.DatasetShape) error {
	rejected := append([]rejection(nil), r.rejected...)
	sort.Slice(rejected, func(i, j int) bool { return rejected[i].id < rejected[j].id })
	for _, rej := range rejected {
		line := rejectedLine{ID: rej.id, Rule: rej.rule, Field: rej.field, DuplicateOf: rej.duplicateOf}
		if rej.example != nil {
			raw, err := renderLine(format, shape, *rej.example)
			if err != nil {
				return err
			}
			line.Example = jsonRaw(raw)
		}
		encoded, err := encodeLine(line)
		if err != nil {
			return err
		}
		if _, err := w.Write(encoded); err != nil {
			return err
		}
	}
	return nil
}

// variantKey turns a recipe's variant into the value the example id hashes:
// HMAC-SHA256 keyed by the seed (16 hex bytes), or empty for no variant. A
// variant may carry record text (a retrieval query); the id is written to
// rejected.jsonl, so an unkeyed hash of the raw text would let anyone confirm
// a guessed text. Keyed by the seed, ids stay stable for the same seed and
// match the group hashes' guarantee: without the seed the text cannot be
// confirmed, and datasets built with different seeds do not link.
func variantKey(seed int64, variant string) string {
	if variant == "" {
		return ""
	}
	return domain.DatasetGroupHash(seed, "variant:"+variant)
}

// sameScrubbedAnswers reports a preference example whose chosen and rejected
// answers are equal after scrubbing (newlines normalised, outer blanks
// trimmed): texts that differed only in a scrubbed part teach nothing.
func sameScrubbedAnswers(e domain.DatasetExample, shape domain.DatasetShape) bool {
	if shape != domain.DatasetShapePreference {
		return false
	}
	return strings.TrimSpace(normalizeNewlines(e.Chosen)) == strings.TrimSpace(normalizeNewlines(e.Rejected))
}
