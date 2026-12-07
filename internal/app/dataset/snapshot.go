package dataset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// ErrNotInSnapshot is returned when a recipe asks for a record the filters
// or the consent kept out.
var ErrNotInSnapshot = errors.New("dataset: record is not in the snapshot")

// Exclusion reasons counted in SelectionStats.Excluded.
const (
	ExcludedQuarantined = "quarantined"
	ExcludedMerged      = "merged"
	ExcludedUnreviewed  = "unreviewed"
	ExcludedProposed    = "proposed"
	ExcludedTrust       = "trust"
	ExcludedWindow      = "window"
	ExcludedHarness     = "harness"
	ExcludedModel       = "model"
	ExcludedGlobal      = "global"
	ExcludedProject     = "project"
	// ExcludedConsent: Consent.AllowRecord refused the record.
	ExcludedConsent = "consent"
	// ExcludedOwnership: Consent.AllowRecord is set and the source does not
	// report the record's owner or visibility (fail closed).
	ExcludedOwnership = "ownership_unknown"
)

// SnapshotOptions configure ReadSnapshot.
type SnapshotOptions struct {
	Filter  domain.DatasetFilter
	Consent Consent
	// Events is optional; without it Snapshot.SessionEvents reports
	// domain.ErrUnsupported.
	Events EventReader
}

// SelectionStats counts what the snapshot selected. It holds counts and
// reasons only, never text.
type SelectionStats struct {
	// Projects is how many projects were read; Unconsented how many existing
	// projects were skipped because they have no consent (only when the
	// filter names no project).
	Projects    int `json:"projects"`
	Unconsented int `json:"unconsented"`
	// Selected counts primary sources per kind, PairOnly the records that
	// may appear only as the rejected side of a pair, Excluded the records
	// left out per reason.
	Selected map[string]int `json:"selected"`
	PairOnly map[string]int `json:"pairOnly"`
	Excluded map[string]int `json:"excluded"`
	// Problems counts files the store could not read.
	Problems int `json:"problems"`
}

// Snapshot is the filtered, consented view of the brain a recipe reads. Every
// slice is sorted by project id, then id, and holds primary and pair-only
// records; PairOnly tells them apart. It is read-only for recipes.
type Snapshot struct {
	Projects  []domain.Project
	Notes     []domain.Note
	Decisions []domain.Decision
	Attempts  []domain.Attempt
	Handoffs  []domain.Handoff
	Takeaways []domain.Takeaway
	Sessions  []domain.Session

	// Revision is the data revision the store reported, or empty.
	Revision string
	Stats    SelectionStats

	entries    map[string]entry
	events     EventReader
	knownHosts []string
	knownUsers []string
	skips      map[string]int
}

// SkipOther is the reason Skip counts a malformed reason under.
const SkipOther = "other"

// Skip counts one candidate the recipe left out on purpose (a decision
// without context, an ambiguous pair). The build writes the counts to the
// manifest (Counts.Skipped). reason must be a short lowercase identifier (the
// meta key shape); anything else is counted as SkipOther, because reasons are
// written as they are and must never carry record text. It is the only
// mutation a recipe may make to the snapshot. A snapshot serves one recipe
// run on one goroutine: Skip is not safe for concurrent use.
func (s *Snapshot) Skip(reason string) {
	if !metaKeyPattern.MatchString(reason) {
		reason = SkipOther
	}
	if s.skips == nil {
		s.skips = map[string]int{}
	}
	s.skips[reason]++
}

// Skipped returns a copy of the skip counts of the recipe run so far.
func (s *Snapshot) Skipped() map[string]int {
	out := make(map[string]int, len(s.skips))
	for k, v := range s.skips {
		out[k] = v
	}
	return out
}

type entry struct {
	index     int
	pairOnly  bool
	strict    bool
	groups    []string
	ownership Ownership
}

// Ref constructors name a record as an example source.
func RefNote(n domain.Note) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindNote, ProjectID: n.ProjectID, ID: n.ID}
}

func RefDecision(d domain.Decision) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindDecision, ProjectID: d.ProjectID, ID: d.ID}
}

func RefAttempt(a domain.Attempt) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindAttempt, ProjectID: a.ProjectID, ID: a.ID}
}

func RefHandoff(h domain.Handoff) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindHandoff, ProjectID: h.ProjectID, ID: h.ID}
}

func RefTakeaway(t domain.Takeaway) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindTakeaway, ProjectID: t.ProjectID, ID: t.ID}
}

func RefSession(s domain.Session) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindSession, ProjectID: s.ProjectID, ID: s.ID}
}

// Contains reports whether the record is in the snapshot (primary or
// pair-only).
func (s *Snapshot) Contains(ref domain.DatasetSourceRef) bool {
	_, ok := s.entries[ref.Key()]
	return ok
}

// PairOnly reports whether the record may appear only as the rejected side
// of a pair: a rejected or superseded decision, a rejected or retired
// takeaway, any superseded record.
func (s *Snapshot) PairOnly(ref domain.DatasetSourceRef) bool {
	e, ok := s.entries[ref.Key()]
	return ok && e.pairOnly
}

// GroupKeys returns the split keys of a record: its sessions, topic, trigger
// and supersede or merge chain. The build adds them to every example that
// uses the record.
func (s *Snapshot) GroupKeys(ref domain.DatasetSourceRef) []string {
	return slices.Clone(s.entries[ref.Key()].groups)
}

// Note returns a note of the snapshot.
func (s *Snapshot) Note(projectID, id string) (domain.Note, bool) {
	return lookup(s, s.Notes, domain.DatasetKindNote, projectID, id)
}

// Decision returns a decision of the snapshot.
func (s *Snapshot) Decision(projectID, id string) (domain.Decision, bool) {
	return lookup(s, s.Decisions, domain.DatasetKindDecision, projectID, id)
}

// Attempt returns an attempt of the snapshot.
func (s *Snapshot) Attempt(projectID, id string) (domain.Attempt, bool) {
	return lookup(s, s.Attempts, domain.DatasetKindAttempt, projectID, id)
}

// Handoff returns a handoff of the snapshot.
func (s *Snapshot) Handoff(projectID, id string) (domain.Handoff, bool) {
	return lookup(s, s.Handoffs, domain.DatasetKindHandoff, projectID, id)
}

// Takeaway returns a takeaway of the snapshot.
func (s *Snapshot) Takeaway(projectID, id string) (domain.Takeaway, bool) {
	return lookup(s, s.Takeaways, domain.DatasetKindTakeaway, projectID, id)
}

// Session returns a session of the snapshot.
func (s *Snapshot) Session(projectID, id string) (domain.Session, bool) {
	return lookup(s, s.Sessions, domain.DatasetKindSession, projectID, id)
}

func lookup[T any](s *Snapshot, values []T, kind, projectID, id string) (T, bool) {
	var zero T
	ref := domain.DatasetSourceRef{Kind: kind, ProjectID: projectID, ID: id}
	e, ok := s.entries[ref.Key()]
	if !ok {
		return zero, false
	}
	return values[e.index], true
}

// SessionEvents returns the event log of a session in the snapshot. A session
// the filters or the consent kept out is ErrNotInSnapshot.
func (s *Snapshot) SessionEvents(ctx context.Context, sess domain.Session, limit int) ([]domain.SessionEvent, error) {
	if !s.Contains(RefSession(sess)) {
		return nil, ErrNotInSnapshot
	}
	if s.events == nil {
		return nil, fmt.Errorf("dataset: session events: %w", domain.ErrUnsupported)
	}
	if limit <= 0 || limit > domain.MaxSessionEvents {
		limit = domain.MaxSessionEvents
	}
	return s.events.ReadSessionEvents(ctx, sess.ID, limit)
}

// Ownership returns the owner and visibility the source reported for a
// record of the snapshot; both are empty when the source does not know them.
func (s *Snapshot) Ownership(ref domain.DatasetSourceRef) Ownership {
	return s.entries[ref.Key()].ownership
}

// strict reports whether a record forces strict scrubbing (its owner is a
// Consent.StrictSubjects id).
func (s *Snapshot) strict(ref domain.DatasetSourceRef) bool {
	return s.entries[ref.Key()].strict
}

// texts returns the free texts of a record of the snapshot, CRLF normalised.
// The build uses them to check that a rejected source's text appears only in
// the Rejected field.
func (s *Snapshot) texts(ref domain.DatasetSourceRef) []string {
	var out []string
	switch ref.Kind {
	case domain.DatasetKindNote:
		if n, ok := s.Note(ref.ProjectID, ref.ID); ok {
			out = []string{n.Title, n.Body}
		}
	case domain.DatasetKindDecision:
		if d, ok := s.Decision(ref.ProjectID, ref.ID); ok {
			out = append(append([]string{d.Title, d.Context}, d.Alternatives...), d.Consequences...)
		}
	case domain.DatasetKindAttempt:
		if a, ok := s.Attempt(ref.ProjectID, ref.ID); ok {
			out = []string{a.Title, a.Hypothesis, a.Result, a.Reason}
		}
	case domain.DatasetKindHandoff:
		if h, ok := s.Handoff(ref.ProjectID, ref.ID); ok {
			out = []string{h.Summary, h.NextAction}
		}
	case domain.DatasetKindTakeaway:
		if t, ok := s.Takeaway(ref.ProjectID, ref.ID); ok {
			out = []string{t.Trigger, t.Recommendation, t.Body}
		}
	case domain.DatasetKindSession:
		if x, ok := s.Session(ref.ProjectID, ref.ID); ok {
			out = []string{x.Summary, x.OutcomeNote}
		}
	}
	for i := range out {
		out[i] = normalizeNewlines(out[i])
	}
	return out
}

// candidate is the selection view of one record of any kind.
type candidate struct {
	ref         domain.DatasetSourceRef
	quarantined bool
	merged      bool
	reviewed    bool
	proposed    bool
	pairOnly    bool
	trust       domain.Trust
	ownership   Ownership
	at          time.Time
	harness     string
	model       string
	groups      []string
}

// ReadSnapshot reads the records the filter and the consent allow. Only list
// methods of src are called. A filter that names a project without consent is
// a *ConsentError; without named projects the unconsented ones are skipped and
// counted, and a brain whose every project lacks consent is a *ConsentError.
func ReadSnapshot(ctx context.Context, src RecordSource, opts SnapshotOptions) (*Snapshot, error) {
	filter := opts.Filter.Normalized()
	if err := filter.Validate(); err != nil {
		return nil, err
	}
	if opts.Consent.Allow == nil {
		return nil, ErrNoConsent
	}
	projects, unconsented, err := selectProjects(ctx, src, filter, opts.Consent)
	if err != nil {
		return nil, err
	}
	r := &reader{
		snap: &Snapshot{
			Projects: projects,
			entries:  map[string]entry{},
			events:   opts.Events,
			Stats: SelectionStats{Projects: len(projects), Unconsented: unconsented,
				Selected: map[string]int{}, PairOnly: map[string]int{}, Excluded: map[string]int{}},
		},
		filter:    filter,
		consent:   opts.Consent,
		projects:  map[string]bool{},
		ownership: map[string]Ownership{},
		models:    map[string]string{},
	}
	for _, p := range projects {
		r.projects[p.ID] = true
		r.homes = append(r.homes, homeNamesOf(p)...)
	}
	if err := r.read(ctx, src); err != nil {
		return nil, err
	}
	if rev, ok := src.(RevisionReader); ok {
		if revision, err := rev.CurrentRevision(ctx); err == nil {
			r.snap.Revision = revision.Value
		}
	}
	return r.snap, nil
}

func selectProjects(ctx context.Context, src RecordSource, filter domain.DatasetFilter, consent Consent) ([]domain.Project, int, error) {
	all, err := src.ListProjects(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("dataset: list projects: %w", err)
	}
	byID := make(map[string]domain.Project, len(all))
	for _, p := range all {
		byID[p.ID] = p
	}
	var selected []domain.Project
	var denied []string
	if len(filter.Projects) > 0 {
		for _, id := range filter.Projects {
			p, ok := byID[id]
			if !ok {
				return nil, 0, fmt.Errorf("dataset: project %q: %w", id, domain.ErrNotFound)
			}
			if !consent.allows(id) {
				denied = append(denied, id)
				continue
			}
			selected = append(selected, p)
		}
		if len(denied) > 0 {
			return nil, 0, &ConsentError{Denied: denied}
		}
	} else {
		for _, p := range all {
			if consent.allows(p.ID) {
				selected = append(selected, p)
			} else {
				denied = append(denied, p.ID)
			}
		}
		if len(selected) == 0 && len(denied) > 0 {
			return nil, 0, &ConsentError{Unconsented: len(denied)}
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].ID < selected[j].ID })
	return selected, len(denied), nil
}

type reader struct {
	snap      *Snapshot
	filter    domain.DatasetFilter
	consent   Consent
	ownership map[string]Ownership
	projects  map[string]bool
	// models maps project + native session id to the session model.
	models map[string]string
	homes  []string
}

func (r *reader) read(ctx context.Context, src RecordSource) error {
	sessions, err := r.listSessions(ctx, src)
	if err != nil {
		return err
	}
	if err := r.readOwnership(ctx, src); err != nil {
		return err
	}
	for _, p := range r.snap.Projects {
		if err := r.readCurated(ctx, src, p.ID); err != nil {
			return err
		}
	}
	if err := r.readTakeaways(ctx, src); err != nil {
		return err
	}
	r.addSessions(sessions)
	r.sortAndIndex()
	r.snap.knownUsers = sortedUnique(append(r.snap.knownUsers, r.homes...))
	r.snap.knownHosts = sortedUnique(r.snap.knownHosts)
	return nil
}

// readOwnership loads the owner and visibility of every record of the
// selected projects when the source knows them.
func (r *reader) readOwnership(ctx context.Context, src RecordSource) error {
	lister, ok := src.(OwnershipLister)
	if !ok {
		return nil
	}
	for _, p := range r.snap.Projects {
		owned, err := lister.ListOwnership(ctx, p.ID)
		if err != nil {
			return fmt.Errorf("dataset: list ownership: %w", err)
		}
		for key, o := range owned {
			r.ownership[key] = o
		}
	}
	return nil
}

// listSessions reads every session once: the selected ones become sources,
// all of them name the hosts and users the scrubber must replace, and their
// models resolve the model filter for curated records.
func (r *reader) listSessions(ctx context.Context, src RecordSource) ([]domain.Session, error) {
	lister, ok := src.(SessionLister)
	if !ok {
		return nil, nil
	}
	sessions, problems, err := lister.ListSessions(ctx, ports.SessionFilter{})
	if err != nil {
		return nil, fmt.Errorf("dataset: list sessions: %w", err)
	}
	r.snap.Stats.Problems += len(problems)
	for _, s := range sessions {
		r.snap.knownHosts = append(r.snap.knownHosts, s.Machine)
		r.snap.knownUsers = append(r.snap.knownUsers, s.User)
		if s.NativeID != "" && s.Model != "" {
			r.models[s.ProjectID+"\x00"+s.NativeID] = s.Model
		}
	}
	return sessions, nil
}

func (r *reader) readCurated(ctx context.Context, src RecordSource, projectID string) error {
	if r.filter.WantsKind(domain.DatasetKindNote) {
		notes, err := src.ListNotes(ctx, projectID)
		if err != nil {
			return fmt.Errorf("dataset: list notes of %s: %w", projectID, err)
		}
		for _, n := range notes {
			c := r.curated(RefNote(n), n.Provenance, n.Validity, n.MergeInfo, n.Taxonomy, contentTime(n.ContentUpdatedAt, n.UpdatedAt, n.CreatedAt))
			r.admit(c, n, func() { r.snap.Notes = append(r.snap.Notes, n) })
		}
	}
	if r.filter.WantsKind(domain.DatasetKindDecision) {
		decisions, err := src.ListDecisions(ctx, projectID)
		if err != nil {
			return fmt.Errorf("dataset: list decisions of %s: %w", projectID, err)
		}
		for _, d := range decisions {
			c := r.curated(RefDecision(d), d.Provenance, d.Validity, d.MergeInfo, d.Taxonomy, contentTime(d.ContentUpdatedAt, d.UpdatedAt, d.CreatedAt))
			switch d.Status {
			case domain.DecisionAccepted:
			case domain.DecisionRejected, domain.DecisionSuperseded:
				c.pairOnly = true
			default:
				c.proposed = true
			}
			r.admit(c, d, func() { r.snap.Decisions = append(r.snap.Decisions, d) })
		}
	}
	if r.filter.WantsKind(domain.DatasetKindAttempt) {
		attempts, err := src.ListAttempts(ctx, projectID)
		if err != nil {
			return fmt.Errorf("dataset: list attempts of %s: %w", projectID, err)
		}
		for _, a := range attempts {
			c := r.curated(RefAttempt(a), a.Provenance, a.Validity, a.MergeInfo, a.Taxonomy, contentTime(a.ContentUpdatedAt, a.UpdatedAt, a.CreatedAt))
			r.admit(c, a, func() { r.snap.Attempts = append(r.snap.Attempts, a) })
		}
	}
	if r.filter.WantsKind(domain.DatasetKindHandoff) {
		handoffs, err := src.ListHandoffs(ctx, projectID)
		if err != nil {
			return fmt.Errorf("dataset: list handoffs of %s: %w", projectID, err)
		}
		for _, h := range handoffs {
			c := r.curated(RefHandoff(h), h.Provenance, h.Validity, h.MergeInfo, h.Taxonomy, contentTime(h.ContentUpdatedAt, h.UpdatedAt, h.CreatedAt))
			r.admit(c, h, func() { r.snap.Handoffs = append(r.snap.Handoffs, h) })
		}
	}
	return nil
}

func (r *reader) curated(ref domain.DatasetSourceRef, prov domain.Provenance, validity domain.Validity,
	merge domain.MergeInfo, tax domain.Taxonomy, at time.Time) candidate {
	project := ref.ProjectID
	c := candidate{
		ref:         ref,
		quarantined: prov.Quarantined(),
		merged:      merge.IsTombstone(),
		reviewed:    prov.ReviewedState(),
		pairOnly:    validity.SupersededBy != "",
		trust:       prov.Trust,
		at:          at,
		harness:     prov.Harness,
		model:       r.models[project+"\x00"+prov.Session],
	}
	c.groups = append(c.groups, recordKey(project, ref.ID))
	c.groups = appendNonEmpty(c.groups, sessionKey(project, prov.Session), sessionKey(project, prov.LastSession),
		topicKey(project, tax.TopicKey), recordKey(project, validity.SupersededBy), recordKey(project, validity.Supersedes),
		recordKey(project, merge.MergedInto))
	for _, id := range merge.MergedFrom {
		c.groups = appendNonEmpty(c.groups, recordKey(project, id))
	}
	return c
}

func (r *reader) readTakeaways(ctx context.Context, src RecordSource) error {
	if !r.filter.WantsKind(domain.DatasetKindTakeaway) {
		return nil
	}
	lister, ok := src.(TakeawayLister)
	if !ok {
		return nil
	}
	takeaways, problems, err := lister.ListTakeaways(ctx, ports.TakeawayFilter{IncludeGlobal: true})
	if err != nil {
		return fmt.Errorf("dataset: list takeaways: %w", err)
	}
	r.snap.Stats.Problems += len(problems)
	for _, t := range takeaways {
		if t.ProjectID == "" {
			r.snap.Stats.Excluded[ExcludedGlobal]++
			continue
		}
		if !r.projects[t.ProjectID] {
			continue
		}
		r.admit(r.takeaway(t), t, func() { r.snap.Takeaways = append(r.snap.Takeaways, t) })
	}
	return nil
}

func (r *reader) takeaway(t domain.Takeaway) candidate {
	project := t.ProjectID
	c := candidate{
		ref:      RefTakeaway(t),
		reviewed: t.Reviewed,
		trust:    t.Trust,
		at:       t.UpdatedAt,
		harness:  t.Harness,
		model:    t.Model,
	}
	switch t.Status {
	case domain.TakeawayAccepted:
	case domain.TakeawayRejected, domain.TakeawayRetired:
		c.pairOnly = true
	default:
		c.proposed = true
	}
	c.groups = append(c.groups, recordKey(project, t.ID))
	c.groups = appendNonEmpty(c.groups, sessionKey(project, t.Session), triggerKey(project, t.Trigger))
	for _, session := range t.ReinforcedBy {
		c.groups = appendNonEmpty(c.groups, sessionKey(project, session))
	}
	for _, ev := range t.Evidence {
		c.groups = appendNonEmpty(c.groups, recordKey(project, ev.ID))
	}
	return c
}

func (r *reader) addSessions(sessions []domain.Session) {
	if !r.filter.WantsKind(domain.DatasetKindSession) {
		return
	}
	for _, s := range sessions {
		if !r.projects[s.ProjectID] {
			continue
		}
		project := s.ProjectID
		c := candidate{
			ref:      RefSession(s),
			reviewed: true,
			at:       s.StartedAt,
			harness:  s.Harness,
			model:    s.Model,
		}
		c.groups = append(c.groups, recordKey(project, s.ID))
		c.groups = appendNonEmpty(c.groups, sessionKey(project, s.NativeID))
		r.admit(c, s, func() { r.snap.Sessions = append(r.snap.Sessions, s) })
	}
}

// admit applies the filter to one candidate and keeps it through keep.
func (r *reader) admit(c candidate, record any, keep func()) {
	c.ownership = r.ownership[c.ref.Key()]
	if reason := r.exclusion(c); reason != "" {
		r.snap.Stats.Excluded[reason]++
		return
	}
	if c.pairOnly {
		r.snap.Stats.PairOnly[c.ref.Kind]++
	} else {
		r.snap.Stats.Selected[c.ref.Kind]++
	}
	r.snap.entries[c.ref.Key()] = entry{pairOnly: c.pairOnly, groups: sortedUnique(c.groups), ownership: c.ownership,
		strict: c.ownership.Owner != "" && slices.Contains(r.consent.StrictSubjects, c.ownership.Owner)}
	r.homes = append(r.homes, homeNamesOf(record)...)
	keep()
}

// exclusion returns why a candidate stays out, or "". The order matters only
// for the reason that is counted.
func (r *reader) exclusion(c candidate) string {
	f := r.filter
	switch {
	case c.quarantined:
		return ExcludedQuarantined
	case c.merged:
		return ExcludedMerged
	case c.proposed && !f.IncludeProposed:
		return ExcludedProposed
	case !c.proposed && !c.reviewed && !f.IncludeUnreviewed:
		return ExcludedUnreviewed
	case f.MinTrust != "" && domain.TrustRank(c.trust) < domain.TrustRank(f.MinTrust):
		return ExcludedTrust
	case !f.InWindow(c.at):
		return ExcludedWindow
	case f.Harness != "" && c.harness != f.Harness:
		return ExcludedHarness
	case f.Model != "" && c.model != f.Model:
		return ExcludedModel
	case r.consent.AllowRecord != nil && (c.ownership.Owner == "" || c.ownership.Visibility == ""):
		return ExcludedOwnership
	case r.consent.AllowRecord != nil && !r.consent.AllowRecord(c.ref, c.ownership.Owner, c.ownership.Visibility):
		return ExcludedConsent
	default:
		return ""
	}
}

func (r *reader) sortAndIndex() {
	s := r.snap
	sortRecords(s.Notes, func(n domain.Note) (string, string) { return n.ProjectID, n.ID })
	sortRecords(s.Decisions, func(d domain.Decision) (string, string) { return d.ProjectID, d.ID })
	sortRecords(s.Attempts, func(a domain.Attempt) (string, string) { return a.ProjectID, a.ID })
	sortRecords(s.Handoffs, func(h domain.Handoff) (string, string) { return h.ProjectID, h.ID })
	sortRecords(s.Takeaways, func(t domain.Takeaway) (string, string) { return t.ProjectID, t.ID })
	sortRecords(s.Sessions, func(x domain.Session) (string, string) { return x.ProjectID, x.ID })
	index(s, s.Notes, RefNote)
	index(s, s.Decisions, RefDecision)
	index(s, s.Attempts, RefAttempt)
	index(s, s.Handoffs, RefHandoff)
	index(s, s.Takeaways, RefTakeaway)
	index(s, s.Sessions, RefSession)
}

func sortRecords[T any](values []T, key func(T) (string, string)) {
	sort.SliceStable(values, func(i, j int) bool {
		pi, ii := key(values[i])
		pj, ij := key(values[j])
		if pi != pj {
			return pi < pj
		}
		return ii < ij
	})
}

func index[T any](s *Snapshot, values []T, ref func(T) domain.DatasetSourceRef) {
	for i, v := range values {
		key := ref(v).Key()
		e := s.entries[key]
		e.index = i
		s.entries[key] = e
	}
}

func contentTime(content, updated, created time.Time) time.Time {
	switch {
	case !content.IsZero():
		return content
	case !updated.IsZero():
		return updated
	default:
		return created
	}
}

// Group keys. They are internal: the data files carry only their hash.
func sessionKey(project, native string) string {
	if strings.TrimSpace(native) == "" {
		return ""
	}
	return "session:" + project + "\x00" + native
}

func topicKey(project, key string) string {
	if strings.TrimSpace(key) == "" {
		return ""
	}
	return "topic:" + project + "\x00" + key
}

func recordKey(project, id string) string {
	if strings.TrimSpace(id) == "" {
		return ""
	}
	return "record:" + project + "\x00" + id
}

func triggerKey(project, trigger string) string {
	normalized := strings.Join(strings.Fields(strings.ToLower(trigger)), " ")
	if normalized == "" {
		return ""
	}
	return "trigger:" + project + "\x00" + normalized
}

func appendNonEmpty(dst []string, values ...string) []string {
	for _, v := range values {
		if v != "" {
			dst = append(dst, v)
		}
	}
	return dst
}

// homeNamesOf returns the user names of the home directory paths a record
// carries anywhere, so a name seen in one path is replaced in every example.
func homeNamesOf(record any) []string {
	raw, err := json.Marshal(record)
	if err != nil {
		return nil
	}
	return scrub.HomeNames(string(raw))
}

func sortedUnique(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// normalizeNewlines turns CRLF (and a lone CR) into LF, so a record written
// on Windows exports the same bytes as one written elsewhere.
func normalizeNewlines(s string) string {
	return newlineReplacer.Replace(s)
}

var newlineReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")
