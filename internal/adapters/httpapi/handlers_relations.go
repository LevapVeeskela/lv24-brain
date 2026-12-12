package httpapi

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Relations on the server (S4 §8). A relation is visible only when the caller
// can see both of its records (the store joins both ends through the reader's
// filter), so no route reveals the id, the kind or the existence of a record
// the caller cannot see: a hidden target answers like a missing one, and a
// replace keeps the relations of the source the caller cannot see untouched.

// relationsRequest is the POST /v1/relations body: the whole relation list of
// one source record, as its frontmatter holds it in local mode.
type relationsRequest struct {
	ProjectID string              `json:"projectId"`
	ID        string              `json:"id"`
	Relations domain.RelationList `json:"relations"`
}

// relationJudgeRequest is the POST /v1/relations/{id}/judge body.
type relationJudgeRequest struct {
	Verdict    domain.RelationStatus `json:"verdict"`
	Reason     string                `json:"reason,omitempty"`
	Confidence *float64              `json:"confidence,omitempty"`
	// By may only lower the judge to "agent": the server stamps "human"
	// for the authenticated person otherwise (S4 review item 5).
	By domain.VerdictBy `json:"by,omitempty"`
}

// stampedVerdictBy is the judge of a verdict: the authenticated person,
// unless the caller declares that an agent acting for them judged. The
// declaration can only lower the weight of a verdict, never raise it.
func stampedVerdictBy(declared domain.VerdictBy) domain.VerdictBy {
	if declared == domain.VerdictByAgent {
		return domain.VerdictByAgent
	}
	return domain.VerdictByHuman
}

// relationPrivateReads lists the ends of relations that are other users'
// private records the caller reads as an admin.
func relationPrivateReads(r *http.Request, relations []ports.ServerRelation) []privateRead {
	reader := ports.RecordReaderFromContext(r.Context())
	if !reader.OthersPrivate {
		return nil
	}
	var reads []privateRead
	for _, relation := range relations {
		if reader.ReadsOthersPrivate(relation.FromVisibility, relation.FromOwner) {
			reads = append(reads, privateRead{Kind: relation.FromKind, ID: relation.FromID, OwnerID: relation.FromOwner})
		}
		if reader.ReadsOthersPrivate(relation.ToVisibility, relation.ToOwner) {
			reads = append(reads, privateRead{Kind: relation.ToKind, ID: relation.ToID, OwnerID: relation.ToOwner})
		}
	}
	return reads
}

// relationFilter parses GET /v1/relations.
func relationFilter(r *http.Request) (ports.ServerRelationFilter, error) {
	limit, offset := limitOffset(r)
	filter := ports.ServerRelationFilter{
		ProjectID:  queryString(r, "project"),
		SourceKind: queryString(r, "sourceKind"),
		SourceID:   queryString(r, "source"),
		TargetID:   queryString(r, "target"),
		Limit:      clampProgramLimit(limit),
		Offset:     max(offset, 0),
	}
	if filter.ProjectID == "" {
		return filter, domain.NewValidationError("project", "is required")
	}
	if filter.SourceKind != "" && !slices.Contains(relationRecordKinds, filter.SourceKind) {
		return filter, domain.NewValidationError("sourceKind", fmt.Sprintf("unknown record kind %q", filter.SourceKind))
	}
	for _, raw := range splitQuery(r, "status") {
		status := domain.RelationStatus(raw)
		if !status.Valid() {
			return filter, domain.NewValidationError("status", fmt.Sprintf("unknown status %q", raw))
		}
		filter.Statuses = append(filter.Statuses, status)
	}
	for _, raw := range splitQuery(r, "relation") {
		kind := domain.RelationKind(raw)
		if !kind.Valid() {
			return filter, domain.NewValidationError("relation", fmt.Sprintf("unknown relation %q", raw))
		}
		filter.Relations = append(filter.Relations, kind)
	}
	return filter, nil
}

// splitQuery reads a repeated or comma-separated query parameter.
func splitQuery(r *http.Request, name string) []string {
	var out []string
	for _, value := range r.URL.Query()[name] {
		for _, part := range strings.Split(value, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// listRelations serves GET /v1/relations?project=.
func (a *API) listRelations(w http.ResponseWriter, r *http.Request) {
	filter, err := relationFilter(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.relationListAllowed(w, r, &filter) {
		return
	}
	items, err := a.store.ListRelations(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.allowPrivateReads(w, r, privateReadList, relationPrivateReads(r, items)) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// relationListAllowed gates a relation listing. Project read lists every
// visible relation, as before. Without it, a caller who may read an org
// record (requireRecordRead) may list that record's relations: the filter
// must name it as source or target, and only relations whose other end is
// an org record too are listed (omitted, not stubbed, in the store before
// LIMIT), so no id or reason of a record the caller cannot read leaks. Any
// other request answers like an unreadable project.
func (a *API) relationListAllowed(w http.ResponseWriter, r *http.Request, filter *ports.ServerRelationFilter) bool {
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	if view.project(filter.ProjectID).level >= levelRead || (filter.SourceID == "" && filter.TargetID == "") ||
		(filter.SourceID != "" && filter.TargetID != "") {
		_, ok := a.requireProject(w, r, filter.ProjectID, levelRead)
		return ok
	}
	anchor := filter.SourceID + filter.TargetID
	refs, err := a.store.LookupRecords(r.Context(), filter.ProjectID, []string{anchor})
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	ref, found := refs[anchor]
	if !found || ref.Visibility.Effective() != domain.VisibilityOrg {
		_, ok := a.requireProject(w, r, filter.ProjectID, levelRead)
		return ok
	}
	if !a.requireRecordRead(w, r, filter.ProjectID, ref.Visibility) {
		return false
	}
	filter.OrgOnly = true
	return true
}

// getRelation serves GET /v1/relations/{id}.
func (a *API) getRelation(w http.ResponseWriter, r *http.Request) {
	relation, ok := a.loadRelation(w, r, privateReadDetail)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, relation)
}

// loadRelation loads the relation of the path through the reader, the project
// ACL and the access audit.
func (a *API) loadRelation(w http.ResponseWriter, r *http.Request, action privateReadAction) (ports.ServerRelation, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return ports.ServerRelation{}, false
	}
	relation, err := a.store.GetRelation(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return ports.ServerRelation{}, false
	}
	if _, ok := a.requireProject(w, r, relation.ProjectID, levelRead); !ok {
		return ports.ServerRelation{}, false
	}
	if !a.allowPrivateReads(w, r, action, relationPrivateReads(r, []ports.ServerRelation{relation})) {
		return ports.ServerRelation{}, false
	}
	return relation, true
}

// setRelations serves POST /v1/relations: it replaces the relations of one
// source record with the list given. Only the relations whose target the
// caller can see are replaced; the others are kept as they are. Every target
// must be a visible record of the same project, else the answer is the same
// 404 as for a missing one.
func (a *API) setRelations(w http.ResponseWriter, r *http.Request) {
	var body relationsRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	relations := body.Relations.Normalize()
	if err := validateRelationRequest(body.ProjectID, body.ID, relations); err != nil {
		a.writeError(w, r, err)
		return
	}
	if _, ok := a.requireProject(w, r, body.ProjectID, levelWrite); !ok {
		return
	}
	source, targets, ok := a.relationEnds(w, r, body.ProjectID, body.ID, relations)
	if !ok {
		return
	}
	before, err := a.store.ListRelations(r.Context(), ports.ServerRelationFilter{
		ProjectID: body.ProjectID, SourceID: source.ID, Limit: maxRelationsPerRecord * 2,
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.checkRelationGraph(r, body.ProjectID, source.ID, func(domain.RelationList) domain.RelationList { return relations }); err != nil {
		a.writeError(w, r, err)
		return
	}
	for _, relation := range relations {
		if !relation.VerdictBy.Valid() {
			a.writeError(w, r, domain.NewValidationError("relations.verdictBy", "must be human or agent"))
			return
		}
	}
	rows := make([]ports.ServerRelation, 0, len(relations))
	now := a.cfg.Now().UTC().Truncate(time.Second)
	for _, relation := range relations {
		rows = append(rows, serverRelationRow(stampVerdict(relation, before, now), targets[relation.Target].Kind))
	}
	replace := make([]string, 0, len(before))
	for _, relation := range before {
		replace = append(replace, relation.ToID)
	}
	if err := a.store.ReplaceRelations(r.Context(), source, replace, rows); err != nil {
		a.writeError(w, r, err)
		return
	}
	after, err := a.store.ListRelations(r.Context(), ports.ServerRelationFilter{
		ProjectID: body.ProjectID, SourceID: source.ID, Limit: maxRelationsPerRecord * 2,
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": relationsChanged(before, after), "items": after})
}

// validateRelationRequest checks the shape of a relation list request.
func validateRelationRequest(projectID, sourceID string, relations domain.RelationList) error {
	if strings.TrimSpace(projectID) == "" {
		return domain.NewValidationError("projectId", "is required")
	}
	if err := domain.ValidateRecordReference("id", sourceID); err != nil {
		return err
	}
	if len(relations) > maxRelationsPerRecord {
		return domain.NewValidationError("relations", fmt.Sprintf("must have at most %d entries", maxRelationsPerRecord))
	}
	return relations.Validate("relations", sourceID)
}

// relationEnds resolves the source and the targets through the reader. Any
// missing or hidden record is the same 404; an admin writing relations of
// another user's private record is audited.
func (a *API) relationEnds(w http.ResponseWriter, r *http.Request, projectID, sourceID string, relations domain.RelationList) (ports.ServerRecordRef, map[string]ports.ServerRecordRef, bool) {
	ids := []string{sourceID}
	for _, relation := range relations {
		ids = append(ids, relation.Target)
	}
	refs, err := a.store.LookupRecords(r.Context(), projectID, ids)
	if err != nil {
		a.writeError(w, r, err)
		return ports.ServerRecordRef{}, nil, false
	}
	for _, id := range ids {
		if _, found := refs[id]; !found {
			writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
			return ports.ServerRecordRef{}, nil, false
		}
	}
	reader := ports.RecordReaderFromContext(r.Context())
	var reads []privateRead
	for _, ref := range refs {
		if reader.ReadsOthersPrivate(ref.Visibility, ref.Owner) {
			reads = append(reads, privateRead{Kind: ref.Kind, ID: ref.ID, OwnerID: ref.Owner})
		}
	}
	if !a.allowPrivateReads(w, r, privateReadWrite, reads) {
		return ports.ServerRecordRef{}, nil, false
	}
	return refs[sourceID], refs, true
}

// checkRelationGraph rejects a supersede or dependency cycle among the
// accepted relations the caller can see (at most maxRelationGraph of them)
// once the relations of sourceID are replaced by edit(their current list).
// Relations the caller cannot see take no part, so the answer never depends
// on a hidden record.
func (a *API) checkRelationGraph(r *http.Request, projectID, sourceID string, edit func(domain.RelationList) domain.RelationList) error {
	existing, err := a.store.ListRelations(r.Context(), ports.ServerRelationFilter{
		ProjectID: projectID, Statuses: []domain.RelationStatus{domain.RelationAccepted},
		Relations: []domain.RelationKind{domain.RelationSupersedes, domain.RelationDependsOn},
		Limit:     maxRelationGraph,
	})
	if err != nil {
		return err
	}
	edges := make(map[string]domain.RelationList, len(existing)+1)
	for _, relation := range existing {
		edges[relation.FromID] = append(edges[relation.FromID], relation.DomainRelation())
	}
	edges[sourceID] = edit(edges[sourceID])
	return domain.ValidateRelationGraph(edges)
}

// stampVerdict applies the /judge stamping to a relation of a full list
// write (POST /v1/relations): a verdict is the server's, never the client's.
// A row whose status and declared judge match the stored row keeps the
// stored judgedAt and verdictBy. A pending row carries no verdict. Any other
// row (new with a verdict, or a changed status or judge) is judged now by
// the caller: human, unless the client declares agent (which only lowers
// it). Who may do this is the same as for /judge: write access.
func stampVerdict(relation domain.Relation, before []ports.ServerRelation, now time.Time) domain.Relation {
	if relation.Status != domain.RelationAccepted && relation.Status != domain.RelationRejected {
		relation.JudgedAt, relation.VerdictBy = time.Time{}, ""
		return relation
	}
	for _, stored := range before {
		if stored.ToID != relation.Target || stored.Relation != relation.Relation {
			continue
		}
		if stored.Status == relation.Status && (relation.VerdictBy == "" || relation.VerdictBy == stored.VerdictBy) {
			relation.JudgedAt, relation.VerdictBy = stored.JudgedAt, stored.VerdictBy
			return relation
		}
		break
	}
	relation.JudgedAt, relation.VerdictBy = now, stampedVerdictBy(relation.VerdictBy)
	return relation
}

// serverRelationRow converts one domain relation of a source to a row.
func serverRelationRow(relation domain.Relation, targetKind string) ports.ServerRelation {
	return ports.ServerRelation{
		ToKind: targetKind, ToID: relation.Target, Relation: relation.Relation, Status: relation.Status,
		Reason: relation.Reason, Confidence: relation.Confidence, JudgedAt: relation.JudgedAt.UTC(), VerdictBy: relation.VerdictBy,
	}
}

// relationsChanged reports whether two listings of one source differ.
func relationsChanged(before, after []ports.ServerRelation) bool {
	if len(before) != len(after) {
		return true
	}
	for i := range before {
		left, right := before[i], after[i]
		if left.ToID != right.ToID || left.Relation != right.Relation || left.Status != right.Status ||
			left.Reason != right.Reason || left.Confidence != right.Confidence || !left.JudgedAt.Equal(right.JudgedAt) ||
			left.VerdictBy != right.VerdictBy {
			return true
		}
	}
	return false
}

// judgeRelation serves POST /v1/relations/{id}/judge: accept or reject one
// relation (a person by default).
func (a *API) judgeRelation(w http.ResponseWriter, r *http.Request) {
	var body relationJudgeRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if body.Verdict != domain.RelationAccepted && body.Verdict != domain.RelationRejected {
		a.writeError(w, r, domain.NewValidationError("verdict", "must be accepted or rejected"))
		return
	}
	if !body.By.Valid() {
		a.writeError(w, r, domain.NewValidationError("by", "must be human or agent"))
		return
	}
	relation, ok := a.loadRelation(w, r, privateReadWrite)
	if !ok {
		return
	}
	if _, ok := a.requireProject(w, r, relation.ProjectID, levelWrite); !ok {
		return
	}
	judged := relation.DomainRelation()
	judged.Status, judged.VerdictBy, judged.JudgedAt = body.Verdict, stampedVerdictBy(body.By), a.cfg.Now().UTC().Truncate(time.Second)
	if body.Reason != "" {
		judged.Reason = body.Reason
	}
	if body.Confidence != nil {
		judged.Confidence = *body.Confidence
	}
	edit := func(current domain.RelationList) domain.RelationList {
		out := make(domain.RelationList, 0, len(current)+1)
		for _, item := range current {
			if item.Target != judged.Target || item.Relation != judged.Relation {
				out = append(out, item)
			}
		}
		return append(out, judged)
	}
	if err := a.validateJudgedList(r, relation, edit); err != nil {
		a.writeError(w, r, err)
		return
	}
	if judged.Status == domain.RelationAccepted {
		if err := a.checkRelationGraph(r, relation.ProjectID, relation.FromID, edit); err != nil {
			a.writeError(w, r, err)
			return
		}
	}
	// replace is nil: the upsert touches exactly (source, target, verb), so
	// the other verbs from source to the same target are kept.
	source := ports.ServerRecordRef{Kind: relation.FromKind, ID: relation.FromID, ProjectID: relation.ProjectID}
	if err := a.store.ReplaceRelations(r.Context(), source, nil, []ports.ServerRelation{serverRelationRow(judged, relation.ToKind)}); err != nil {
		a.writeError(w, r, err)
		return
	}
	stored, err := a.store.GetRelation(r.Context(), relation.ID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stored)
}

// validateJudgedList validates the source's whole visible relation list with
// the judged row replaced, the rule a full relation write must pass.
func (a *API) validateJudgedList(r *http.Request, relation ports.ServerRelation, edit func(domain.RelationList) domain.RelationList) error {
	current, err := a.store.ListRelations(r.Context(), ports.ServerRelationFilter{
		ProjectID: relation.ProjectID, SourceID: relation.FromID, Limit: maxRelationsPerRecord * 2,
	})
	if err != nil {
		return err
	}
	list := make(domain.RelationList, 0, len(current))
	for _, item := range current {
		list = append(list, item.DomainRelation())
	}
	return edit(list).Normalize().Validate("relations", relation.FromID)
}

// relationRecordKinds are the record kinds a relation joins.
var relationRecordKinds = []string{"note", "decision", "attempt", "handoff"}
