package app

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// `brain unify relations` (spec S8 WP3): the relations a memory store keeps
// between its memories become brain relations between the records those
// memories were promoted to. Both ends are resolved through the identity map
// of the project's current records; nothing else is created. A relation
// already on the pair is never overwritten, with one narrow exception: an
// accepted import replaces an unjudged relates_to candidate (see
// isUnjudgedCandidate). Output is content-free: counts, verbs and, for
// failures only, record ids.
//
// Compatibility rule: data repositories are shared between engines of
// different versions, and every engine validates each relation entry on read.
// This command therefore writes only verbs, statuses and fields every engine
// since 0.18.0 reads (ImportedRelationVerbs, ImportedRelationStatuses); an
// imported relation carries no import marker of its own.

// Limits of one run.
const (
	// MaxUnifyRelations bounds the relations one run reads from a store.
	MaxUnifyRelations = 200000
	// maxUnifyRelationFailures bounds the failed record ids in a result.
	maxUnifyRelationFailures = 20
	// maxImportedReasonBytes is the domain bound of a stored relation reason.
	maxImportedReasonBytes = 500
)

// ImportedRelationNoReason is the reason of an accepted import whose store
// kept none: a verdict always carries a reason.
const ImportedRelationNoReason = "Judged in the source store; no reason was stored."

// ImportedRelationVerbs are the only verbs this command writes; each exists
// unchanged since engine 0.18.0.
var ImportedRelationVerbs = []domain.RelationKind{
	domain.RelationRelatesTo, domain.RelationCompatible, domain.RelationScoped,
	domain.RelationSupersedes, domain.RelationConflictsWith, domain.RelationNotConflict,
}

// ImportedRelationStatuses are the only statuses this command writes.
var ImportedRelationStatuses = []domain.RelationStatus{domain.RelationAccepted, domain.RelationPending}

// Foreign judgment states the mapping knows (Engram's vocabulary).
const (
	foreignJudged   = "judged"
	foreignPending  = "pending"
	foreignOrphaned = "orphaned"
)

// symmetricImportVerbs are the imported verbs that say the same thing read
// from either end; supersedes is directed.
var symmetricImportVerbs = map[domain.RelationKind]bool{
	domain.RelationRelatesTo: true, domain.RelationCompatible: true, domain.RelationScoped: true,
	domain.RelationConflictsWith: true, domain.RelationNotConflict: true,
}

// UnifyRelationsOptions selects the connection and the mode of a run.
type UnifyRelationsOptions struct {
	// ConnectionID is the memory connection (required).
	ConnectionID string
	// ProjectID is the project of both ends; empty selects the connection's
	// only mapped project.
	ProjectID string
	// DryRun counts what a run would write and writes nothing.
	DryRun bool
	// AllowProtected lets the run write into a protected project, like
	// `brain promote --allow-protected`.
	AllowProtected bool
	// MemoryProviders lists the providers that emit memory items.
	MemoryProviders []string
	// Sources builds the connection's source (required).
	Sources ports.SourceLookup
}

// UnifyRelationsResult is the content-free summary of a run.
type UnifyRelationsResult struct {
	ConnectionID string `json:"connection"`
	ProjectID    string `json:"project"`
	// NoRelations is true when the store keeps no relations at all.
	NoRelations bool `json:"no_relations"`
	Read        int  `json:"read"`
	Written     int  `json:"written"`
	// ReplacedPending counts unjudged relates_to candidates an accepted
	// import replaced, and reverse candidates it removed.
	ReplacedPending    int `json:"replaced_pending"`
	Already            int `json:"already"`
	KeptExisting       int `json:"kept_existing"`
	Unresolved         int `json:"unresolved"`
	SkippedUnjudged    int `json:"skipped_unjudged"`
	SkippedOrphaned    int `json:"skipped_orphaned"`
	SkippedSuperseded  int `json:"skipped_superseded"`
	SkippedUnknownVerb int `json:"skipped_unknown_verb"`
	RejectedInvalid    int `json:"rejected_invalid"`
	Failed             int `json:"failed"`
	RecordsChanged     int `json:"records_changed"`
	// Remaining counts planned changes an interrupted run did not reach. An
	// interrupt while the store is read plans nothing, so it stays 0.
	Remaining     int            `json:"remaining"`
	WrittenByVerb map[string]int `json:"written_by_verb"`
	// FailedRecords lists at most 20 record ids whose relation list could not
	// be written.
	FailedRecords []string `json:"failed_records,omitempty"`
	DryRun        bool     `json:"dry_run"`
	Interrupted   bool     `json:"interrupted"`
}

// UnifyRelations imports the relations of one memory connection. It never
// stops on one record's failure; a cancelled ctx stops it between records and
// the result says so. Usage problems (unknown connection or project, a source
// without relations) are validation errors; a protected project is a
// domain.ProtectedError unless AllowProtected.
func (a *App) UnifyRelations(ctx context.Context, opts UnifyRelationsOptions) (UnifyRelationsResult, error) {
	if a.deps.Connections == nil || a.deps.Store == nil {
		return UnifyRelationsResult{}, notImplemented("unify relations: connections and records")
	}
	setter, ok := a.deps.Store.(ports.RecordRelationSetter)
	if !ok {
		return UnifyRelationsResult{}, fmt.Errorf("%w: this store cannot change relations", domain.ErrUnsupported)
	}
	// Setup reads are short and write nothing; a cancel is honoured while
	// the store is paged and between records, so a run always reports.
	setup := context.WithoutCancel(ctx)
	connection, projectID, source, relations, err := a.unifyRelationsTarget(setup, opts)
	if err != nil {
		return UnifyRelationsResult{}, err
	}
	// Refuse a protected project once, before anything is read from the
	// store, dry run included.
	if err := a.checkWriteProtection(projectID, "", opts.AllowProtected); err != nil {
		return UnifyRelationsResult{}, err
	}
	result := UnifyRelationsResult{ConnectionID: connection.ID, ProjectID: projectID, DryRun: opts.DryRun, WrittenByVerb: map[string]int{}}
	foreign, absent, err := readForeignRelations(ctx, relations)
	result.NoRelations, result.Read = absent, len(foreign)
	if err != nil {
		if ctx.Err() != nil {
			// Nothing is planned yet: Remaining stays 0 and a rerun reads
			// the store again.
			result.Interrupted = true
			return result, nil
		}
		return UnifyRelationsResult{}, err
	}
	records, err := a.projectRecords(setup, projectID)
	if err != nil {
		return UnifyRelationsResult{}, err
	}
	plan := newRelationImportPlan(records, newIngestPolicy(connection, source.Descriptor()))
	for _, relation := range orderForeignRelations(foreign) {
		plan.add(relation, &result)
	}
	a.applyRelationImport(ctx, setup, setter, projectID, connection.ID, plan, opts.DryRun, &result)
	return result, nil
}

// unifyRelationsTarget resolves the connection, the project and the source
// with relations.
func (a *App) unifyRelationsTarget(ctx context.Context, opts UnifyRelationsOptions) (domain.Connection, string, ports.Source, ports.RelationSource, error) {
	if strings.TrimSpace(opts.ConnectionID) == "" {
		return domain.Connection{}, "", nil, nil, domain.NewValidationError("source", "is required")
	}
	connections, err := a.unifyConnections(ctx, UnifyReportOptions{ConnectionID: opts.ConnectionID, MemoryProviders: opts.MemoryProviders})
	if err != nil {
		return domain.Connection{}, "", nil, nil, err
	}
	connection := connections[0]
	projectID, err := a.unifyRelationsProject(ctx, opts.ProjectID, connection)
	if err != nil {
		return domain.Connection{}, "", nil, nil, err
	}
	if opts.Sources == nil {
		return domain.Connection{}, "", nil, nil, domain.NewValidationError("source", "no source lookup is available in this mode")
	}
	source, found, err := opts.Sources.Source(ctx, connection.ID)
	if err != nil {
		return domain.Connection{}, "", nil, nil, fmt.Errorf("build the source of connection %q: %w", connection.ID, err)
	}
	if !found {
		return domain.Connection{}, "", nil, nil, domain.NewValidationError("source", fmt.Sprintf("unknown connection %q", connection.ID))
	}
	relations, ok := source.(ports.RelationSource)
	if !ok {
		return domain.Connection{}, "", nil, nil, domain.NewValidationError("source", fmt.Sprintf(
			"connection %q (provider %s) keeps no relations between memories", connection.ID, connection.Provider))
	}
	return connection, projectID, source, relations, nil
}

// unifyRelationsProject is the explicit project, else the connection's only
// mapped project.
func (a *App) unifyRelationsProject(ctx context.Context, explicit string, connection domain.Connection) (string, error) {
	projectID, err := a.unifyProject(ctx, explicit)
	if err != nil || projectID != "" {
		return projectID, err
	}
	if len(connection.Projects) == 1 {
		return a.unifyProject(ctx, connection.Projects[0])
	}
	return "", domain.NewValidationError("project", fmt.Sprintf(
		"connection %q maps %d projects; pass --project", connection.ID, len(connection.Projects)))
}

// readForeignRelations pages the whole relation list of the store. absent is
// true when the store keeps none.
func readForeignRelations(ctx context.Context, source ports.RelationSource) ([]ports.ForeignRelation, bool, error) {
	var out []ports.ForeignRelation
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return out, false, err
		}
		page, err := source.ReadRelations(ctx, ports.RelationPageRequest{Cursor: cursor, Limit: ports.MaxRelationPage})
		if err != nil {
			return out, false, err
		}
		if page.Absent {
			return nil, true, nil
		}
		out = append(out, page.Relations...)
		if len(out) > MaxUnifyRelations {
			return nil, false, fmt.Errorf("the store holds more than %d relations; this run reads at most that many", MaxUnifyRelations)
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			return out, false, nil
		}
		cursor = page.NextCursor
	}
}

// orderForeignRelations puts judged relations first, then pending ones, the
// newest first within each, then the store id: when the store holds several
// rows for one pair, the newest judgment is the one the pair receives.
func orderForeignRelations(relations []ports.ForeignRelation) []ports.ForeignRelation {
	ordered := append([]ports.ForeignRelation(nil), relations...)
	rank := func(relation ports.ForeignRelation) int {
		switch foreignStatus(relation) {
		case foreignJudged:
			return 0
		case foreignPending:
			return 1
		}
		return 2
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		if rank(left) != rank(right) {
			return rank(left) < rank(right)
		}
		if !left.UpdatedAt.Equal(right.UpdatedAt) {
			return left.UpdatedAt.After(right.UpdatedAt)
		}
		return left.ID < right.ID
	})
	return ordered
}

func foreignStatus(relation ports.ForeignRelation) string {
	return strings.ToLower(strings.TrimSpace(relation.JudgmentStatus))
}

// relationChange is one planned change of a record's relation list.
type relationChange struct {
	verb domain.RelationKind
	// replaced is true when the change replaced or removed an unjudged
	// candidate instead of adding a relation to an empty pair.
	replaced bool
}

// relationImportPlan is the in-memory state of one run: the current relation
// list of every record as the run would leave it, the changes per record and
// the identity map.
type relationImportPlan struct {
	policy  ingestPolicy
	records map[string]Record
	// origins maps an external id to the records that carry it.
	origins map[string][]string
	// lists is the relation list of each record as the run would leave it.
	lists map[string]domain.RelationList
	// changes are the planned changes, per record.
	changes map[string][]relationChange
}

func newRelationImportPlan(records []Record, policy ingestPolicy) *relationImportPlan {
	plan := &relationImportPlan{
		policy: policy, records: make(map[string]Record, len(records)), origins: map[string][]string{},
		lists: make(map[string]domain.RelationList, len(records)), changes: map[string][]relationChange{},
	}
	for _, record := range records {
		id := record.Summary().ID
		plan.records[id] = record
		plan.lists[id] = record.Relations().Normalize()
		for _, origin := range record.Origins() {
			if !containsString(plan.origins[origin.ID], id) {
				plan.origins[origin.ID] = append(plan.origins[origin.ID], id)
			}
		}
	}
	return plan
}

// resolve returns the current record of the project carrying the external
// id, or one of its legacy forms; "" when none does. With several records the
// smallest id wins, so a run is deterministic.
func (p *relationImportPlan) resolve(externalID string) string {
	externalID = strings.TrimSpace(externalID)
	if externalID == "" {
		return ""
	}
	var found []string
	for _, id := range append([]string{externalID}, domain.LegacyExternalIDs(externalID)...) {
		found = append(found, p.origins[id]...)
	}
	if len(found) == 0 {
		return ""
	}
	sort.Strings(found)
	return found[0]
}

// relationSkip is why a foreign relation is not written before its ends are
// resolved.
type relationSkip int

const (
	relationSkipNone relationSkip = iota
	relationSkipUnjudged
	relationSkipOrphaned
	relationSkipSuperseded
	relationSkipUnknownVerb
)

// add classifies one foreign relation and, when it is to be written, records
// it in the plan. Every relation lands in exactly one counter.
func (p *relationImportPlan) add(foreign ports.ForeignRelation, result *UnifyRelationsResult) {
	relation, skip := p.mapRelation(foreign)
	switch skip {
	case relationSkipUnjudged:
		result.SkippedUnjudged++
		return
	case relationSkipOrphaned:
		result.SkippedOrphaned++
		return
	case relationSkipSuperseded:
		result.SkippedSuperseded++
		return
	case relationSkipUnknownVerb:
		result.SkippedUnknownVerb++
		return
	}
	sourceID, targetID := p.resolve(foreign.SourceExternalID), p.resolve(foreign.TargetExternalID)
	if sourceID == "" || targetID == "" {
		result.Unresolved++
		return
	}
	relation.Target = targetID
	if err := relation.Validate("relation", sourceID); err != nil {
		result.RejectedInvalid++
		return
	}
	accepted := relation.Status == domain.RelationAccepted
	existing := p.lists[sourceID].ForTarget(targetID)
	switch {
	case len(existing) == 1 && sameImportedRelation(existing[0], relation):
		result.Already++
	case len(existing) == 0:
		if !p.setPair(sourceID, targetID, relation, false) {
			result.RejectedInvalid++
			return
		}
	case accepted && len(existing) == 1 && isUnjudgedCandidate(existing[0]):
		if !p.setPair(sourceID, targetID, relation, true) {
			result.RejectedInvalid++
			return
		}
	default:
		result.KeptExisting++
		return
	}
	if accepted && symmetricImportVerbs[relation.Relation] {
		p.dropReverseCandidate(targetID, sourceID)
	}
}

// setPair makes relation the only entry of the source record for target. It
// reports false when the resulting list does not validate; the plan is then
// unchanged.
func (p *relationImportPlan) setPair(sourceID, targetID string, relation domain.Relation, replaced bool) bool {
	next := append(p.lists[sourceID].Without(targetID), relation)
	if next.Validate("relations", sourceID) != nil {
		return false
	}
	p.lists[sourceID] = next
	p.changes[sourceID] = append(p.changes[sourceID], relationChange{verb: relation.Relation, replaced: replaced})
	return true
}

// dropReverseCandidate removes the unjudged relates_to candidate the other
// record holds for the pair, once the pair is judged by an accepted symmetric
// import: it would otherwise stay in the review queue as a duplicate.
func (p *relationImportPlan) dropReverseCandidate(ownerID, targetID string) {
	list, ok := p.lists[ownerID]
	if !ok {
		return
	}
	candidate, found := list.Find(targetID, domain.RelationRelatesTo)
	if !found || !isUnjudgedCandidate(candidate) {
		return
	}
	next := make(domain.RelationList, 0, len(list))
	for _, relation := range list {
		if relation.Target == targetID && relation.Relation == domain.RelationRelatesTo {
			continue
		}
		next = append(next, relation)
	}
	p.lists[ownerID] = next
	p.changes[ownerID] = append(p.changes[ownerID], relationChange{verb: domain.RelationRelatesTo, replaced: true})
}

// isUnjudgedCandidate reports whether a stored relation is an unjudged
// relates_to candidate: what the brain's candidate detection writes, or an
// earlier pending import. Only such an entry may be replaced by an import.
func isUnjudgedCandidate(relation domain.Relation) bool {
	relation = relation.Normalize()
	return relation.Relation == domain.RelationRelatesTo && relation.Status == domain.RelationPending &&
		relation.JudgedAt.IsZero() && relation.VerdictBy == ""
}

// mapRelation maps the stored verb and judgment to a brain relation without a
// target. Order of the rules: a superseded row, an orphaned one, a verbless
// candidate, a verb the source maps to no brain verb, then the judgment. A
// judged relation is accepted with the store's judge, except supersedes,
// which a person must confirm and is therefore pending; a pending relation
// with a real verb stays pending; any other judgment state is unjudged.
func (p *relationImportPlan) mapRelation(foreign ports.ForeignRelation) (domain.Relation, relationSkip) {
	status := foreignStatus(foreign)
	switch {
	case foreign.Superseded:
		return domain.Relation{}, relationSkipSuperseded
	case status == foreignOrphaned:
		return domain.Relation{}, relationSkipOrphaned
	}
	verb := strings.ToLower(strings.TrimSpace(foreign.Verb))
	// Engram stores the verb "pending" for a candidate nobody gave a verb.
	if verb == "" || verb == foreignPending {
		return domain.Relation{}, relationSkipUnjudged
	}
	if !importableVerb(foreign.Kind) {
		return domain.Relation{}, relationSkipUnknownVerb
	}
	relation := domain.Relation{
		Relation: foreign.Kind, Reason: p.importedReason(foreign.Reason),
		Confidence: importedConfidence(foreign.Confidence), Status: domain.RelationPending,
	}
	switch {
	case status == foreignJudged && foreign.Kind != domain.RelationSupersedes:
		relation.Status = domain.RelationAccepted
		relation.JudgedAt = importedJudgedAt(foreign)
		relation.VerdictBy = importedVerdictBy(foreign.JudgedBy)
		if relation.Reason == "" {
			relation.Reason = ImportedRelationNoReason
		}
	case status == foreignJudged, status == foreignPending:
	default:
		return domain.Relation{}, relationSkipUnjudged
	}
	return relation, relationSkipNone
}

func importableVerb(kind domain.RelationKind) bool {
	for _, known := range ImportedRelationVerbs {
		if kind == known {
			return true
		}
	}
	return false
}

// importedVerdictBy keeps the judge the source mapped; a source that names
// none is counted as an agent, like `brain migrate --from engram` does.
func importedVerdictBy(by domain.VerdictBy) domain.VerdictBy {
	if by == domain.VerdictByHuman {
		return domain.VerdictByHuman
	}
	return domain.VerdictByAgent
}

// sameImportedRelation reports whether the stored relation of the pair is the
// one this import would write: same verb and status. A second run counts it
// as already written.
func sameImportedRelation(stored, imported domain.Relation) bool {
	stored, imported = stored.Normalize(), imported.Normalize()
	return stored.Relation == imported.Relation && stored.Status == imported.Status
}

// importedReason cleans a stored reason like any imported text (redaction,
// e-mail hashing for personal-data sources) and cuts it to the domain bound
// on a rune boundary.
func (p *relationImportPlan) importedReason(reason string) string {
	p.policy.cleanText(&reason)
	reason = strings.TrimSpace(reason)
	if len(reason) <= maxImportedReasonBytes {
		return reason
	}
	cut := maxImportedReasonBytes
	for cut > 0 && !utf8.RuneStart(reason[cut]) {
		cut--
	}
	return strings.TrimSpace(reason[:cut])
}

func importedConfidence(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	return math.Min(value, 1)
}

func importedJudgedAt(foreign ports.ForeignRelation) time.Time {
	if !foreign.UpdatedAt.IsZero() {
		return foreign.UpdatedAt.UTC()
	}
	return foreign.CreatedAt.UTC()
}

// applyRelationImport writes the planned lists, one rewrite per changed record
// in id order. A dry run only counts. A cancelled ctx stops between records.
func (a *App) applyRelationImport(ctx, setup context.Context, setter ports.RecordRelationSetter, projectID, connectionID string,
	plan *relationImportPlan, dryRun bool, result *UnifyRelationsResult) {
	ids := make([]string, 0, len(plan.changes))
	for id := range plan.changes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		changes := plan.changes[id]
		if ctx.Err() != nil {
			result.Interrupted = true
			result.Remaining += len(changes)
			continue
		}
		if !dryRun && !a.writeImportedRelations(setup, setter, projectID, connectionID, plan.records[id], plan.lists[id], len(changes)) {
			result.Failed += len(changes)
			if len(result.FailedRecords) < maxUnifyRelationFailures {
				result.FailedRecords = append(result.FailedRecords, id)
			}
			continue
		}
		result.RecordsChanged++
		for _, change := range changes {
			if change.replaced {
				result.ReplacedPending++
			} else {
				result.Written++
				result.WrittenByVerb[string(change.verb)]++
			}
		}
	}
}

// writeImportedRelations replaces one record's relation list through the
// single relation write path, then re-projects the record as read before the
// write into the index (a failed index update marks the index dirty for
// repair) and adds one journal line. It reports whether the list was written.
func (a *App) writeImportedRelations(ctx context.Context, setter ports.RecordRelationSetter, projectID, connectionID string,
	record Record, relations domain.RelationList, count int) bool {
	summary := record.Summary()
	// The list is planned from the records as the run read them; a record
	// whose relations changed since then fails, and the next run plans again.
	current, err := a.GetRecord(ctx, projectID, summary.ID)
	if err != nil || !reflect.DeepEqual(current.Relations().Normalize(), record.Relations().Normalize()) {
		return false
	}
	if _, err := setter.SetRecordRelations(ctx, projectID, summary.Kind, summary.ID, relations); err != nil {
		return false
	}
	_ = a.upsertIndex(ctx, recordDocument(current.SetRelations(relations)))
	_ = a.journalWrite(ctx, JournalRelation, projectID, summary.ID,
		fmt.Sprintf("%s: %d relation changes imported from %s", summary.ID, count, connectionID))
	return true
}
