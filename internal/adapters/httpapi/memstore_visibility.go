package httpapi

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// recordAccess is the visibility and owner of one knowledge record.
type recordAccess struct {
	visibility domain.Visibility
	owner      string
}

// visibleTo applies the reader of ctx (S4 §5). It is the in-memory mirror of
// the PostgreSQL predicate (postgres.visibilityClause): both delegate the
// rule to domain.RecordReader.CanSee.
func visibleTo(ctx context.Context, visibility domain.Visibility, owner string) bool {
	return ports.RecordReaderFromContext(ctx).CanSee(visibility, owner)
}

// allowsRecord reports whether a record of projectID with visibility passes
// the scope: org records bypass the project ACL but not OrgOnly.
func (s ProjectScope) allowsRecord(projectID string, visibility domain.Visibility) bool {
	if visibility.Effective() == domain.VisibilityOrg {
		return len(s.OrgOnly) == 0 || slices.Contains(s.OrgOnly, projectID)
	}
	return !s.NoProjects && s.allows(projectID)
}

// Revision detail keys stamped on the knowledge revisions that fix a
// record's visibility from then on: create, delete and share. They match the
// PostgreSQL store (postgres.recordStamp), so both stores return the same
// detail for the same operation.
const (
	revisionVisibilityKey = "visibility"
	revisionOwnerKey      = "created_by"
)

// recordStamp is the revision detail of a create, delete or share: project_id
// plus the visibility and owner later revisions are judged by; extra keys (a
// decision's status) are kept.
func recordStamp(projectID string, visibility domain.Visibility, owner string, extra map[string]any) map[string]any {
	detail := make(map[string]any, len(extra)+2)
	for key, value := range extra {
		detail[key] = value
	}
	detail[revisionVisibilityKey] = string(visibility.Effective())
	detail[revisionOwnerKey] = owner
	return projectDetail(projectID, detail)
}

// stampOf returns the visibility stamp of a revision, if it carries one.
func stampOf(record RevisionRecord) (recordAccess, bool) {
	visibility, ok := record.Detail[revisionVisibilityKey].(string)
	if !ok {
		return recordAccess{}, false
	}
	owner, _ := record.Detail[revisionOwnerKey].(string)
	return recordAccess{visibility: domain.Visibility(visibility), owner: owner}, true
}

func entityKey(kind, id string) string { return kind + "/" + id }

// revisionTrailAccess judges each knowledge revision by the same rule as the
// PostgreSQL store (postgres.revisionAccessJoin): the newest stamp at or
// before it, else the live record, else the newest stamp of the entity, else
// project. Revisions must be observed in ascending id order.
type revisionTrailAccess struct {
	m          *MemoryStore
	atOrBefore map[string]recordAccess
	newest     map[string]recordAccess
}

// newRevisionAccessLocked prepares the rule for one pass over m.revisions.
// The caller holds m.mu.
func (m *MemoryStore) newRevisionAccessLocked() *revisionTrailAccess {
	trail := &revisionTrailAccess{m: m, atOrBefore: map[string]recordAccess{}, newest: map[string]recordAccess{}}
	for _, record := range m.revisions {
		if stamp, ok := stampOf(record); ok && knowledgeKinds[record.EntityKind] {
			trail.newest[entityKey(record.EntityKind, record.EntityID)] = stamp
		}
	}
	return trail
}

// observe records the stamp of record, if any.
func (t *revisionTrailAccess) observe(record RevisionRecord) {
	if stamp, ok := stampOf(record); ok && knowledgeKinds[record.EntityKind] {
		t.atOrBefore[entityKey(record.EntityKind, record.EntityID)] = stamp
	}
}

// access resolves the visibility and owner record is judged by; ok is false
// for entities that are not knowledge records.
func (t *revisionTrailAccess) access(record RevisionRecord) (recordAccess, bool) {
	if !knowledgeKinds[record.EntityKind] {
		return recordAccess{}, false
	}
	key := entityKey(record.EntityKind, record.EntityID)
	if stamp, ok := t.atOrBefore[key]; ok {
		return stamp, true
	}
	if live, ok := t.m.liveAccessLocked(record.EntityKind, record.EntityID); ok {
		return live, true
	}
	if stamp, ok := t.newest[key]; ok {
		return stamp, true
	}
	return recordAccess{visibility: domain.VisibilityProject}, true
}

// liveAccessLocked returns the visibility and owner of a live knowledge
// record. The caller holds m.mu.
func (m *MemoryStore) liveAccessLocked(kind, id string) (recordAccess, bool) {
	switch kind {
	case ports.RecordNote:
		if record, ok := m.notes[id]; ok {
			return recordAccess{record.Visibility, record.CreatedBy}, true
		}
	case ports.RecordDecision:
		if record, ok := m.decisions[id]; ok {
			return recordAccess{record.Visibility, record.CreatedBy}, true
		}
	case ports.RecordAttempt:
		if record, ok := m.attempts[id]; ok {
			return recordAccess{record.Visibility, record.CreatedBy}, true
		}
	case ports.RecordHandoff:
		if record, ok := m.handoffs[id]; ok {
			return recordAccess{record.Visibility, record.CreatedBy}, true
		}
	}
	return recordAccess{}, false
}

// SetRecordVisibility changes the visibility of one knowledge record and
// bumps its revision.
func (m *MemoryStore) SetRecordVisibility(ctx context.Context, kind, id string, visibility domain.Visibility, expected int64) (domain.SyncRevision, error) {
	if strings.TrimSpace(id) == "" {
		return domain.SyncRevision{}, domain.NewValidationError("record.id", "is required")
	}
	if _, ok := recordMemoryKind(kind); !ok {
		return domain.SyncRevision{}, domain.NewValidationError("kind", fmt.Sprintf("unknown record kind %q", kind))
	}
	if !visibility.Valid() {
		return domain.SyncRevision{}, domain.NewValidationError("visibility", fmt.Sprintf("unknown visibility %q", visibility))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch kind {
	case ports.RecordNote:
		return setVisibilityLocked(ctx, m, m.notes, kind, id, visibility, expected,
			func(r NoteRecord) (string, string, int64) { return r.ProjectID, r.CreatedBy, r.Revision },
			func(r *NoteRecord, v domain.Visibility, rev int64) { r.Visibility, r.Revision = v, rev })
	case ports.RecordDecision:
		return setVisibilityLocked(ctx, m, m.decisions, kind, id, visibility, expected,
			func(r DecisionRecord) (string, string, int64) { return r.ProjectID, r.CreatedBy, r.Revision },
			func(r *DecisionRecord, v domain.Visibility, rev int64) { r.Visibility, r.Revision = v, rev })
	case ports.RecordAttempt:
		return setVisibilityLocked(ctx, m, m.attempts, kind, id, visibility, expected,
			func(r AttemptRecord) (string, string, int64) { return r.ProjectID, r.CreatedBy, r.Revision },
			func(r *AttemptRecord, v domain.Visibility, rev int64) { r.Visibility, r.Revision = v, rev })
	default:
		return setVisibilityLocked(ctx, m, m.handoffs, kind, id, visibility, expected,
			func(r HandoffRecord) (string, string, int64) { return r.ProjectID, r.CreatedBy, r.Revision },
			func(r *HandoffRecord, v domain.Visibility, rev int64) { r.Visibility, r.Revision = v, rev })
	}
}

// setVisibilityLocked is the compare-and-swap visibility write shared by the
// four knowledge maps. The caller holds m.mu for writing.
func setVisibilityLocked[T any](
	ctx context.Context, m *MemoryStore, records map[string]T, kind, id string,
	visibility domain.Visibility, expected int64,
	shape func(T) (string, string, int64), apply func(*T, domain.Visibility, int64),
) (domain.SyncRevision, error) {
	current, ok := records[id]
	if !ok {
		return domain.SyncRevision{}, domain.ErrNotFound
	}
	projectID, owner, revisionID := shape(current)
	if expected > 0 && revisionID != expected {
		return domain.SyncRevision{}, &ConflictError{Entity: kind, ID: id, Expected: expected, Current: revisionID}
	}
	revision := m.nextRevisionLocked(ctx, kind, id, "visibility", recordStamp(projectID, visibility, owner, nil))
	apply(&current, visibility, revisionValue(revision))
	records[id] = current
	return revision, nil
}
