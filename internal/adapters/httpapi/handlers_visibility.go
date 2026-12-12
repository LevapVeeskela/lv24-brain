package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Visibility in the HTTP layer (S4 §5). The store hides private records
// (see Store); this file holds what only the HTTP layer knows:
//
//   - the reader of a request (recordReader), attached to the context by
//     withAuth for every authenticated route;
//   - the org rule: an org record bypasses the project ACL (not a token's
//     project allow-list) on routes addressed by record id and on
//     cross-project reads (search without projectId, revisions, events).
//     Routes addressed by project (/v1/projects/{id}/...) keep the project
//     gate, so an org record never reveals a restricted project's listing;
//   - which visibility a write may set, and the share route.

// AuditRecordVisibility is the security audit action of a visibility change.
const AuditRecordVisibility = "record.visibility.changed"

// recordReader derives the visibility reader of the authenticated caller
// from the capability table and its token scopes (callerCan): a member reads
// its own private records, an admin token with the admin scope reads every
// private record. The context must already carry principal and grant.
func recordReader(ctx context.Context) domain.RecordReader {
	principal, ok := principalFrom(ctx)
	if !ok {
		return domain.RecordReader{}
	}
	return domain.RecordReader{
		UserID:        principal.User.ID,
		OwnPrivate:    callerCan(ctx, domain.CapReadOwnPrivate),
		OthersPrivate: callerCan(ctx, domain.CapReadOthersPrivate),
	}
}

// maxWritableVisibility is the widest visibility the caller may give a record:
// org needs projects.manage (it opens a record past the project ACL, which
// admins own), project needs records.write, private needs
// records.read_own_private (an owner must be able to read what it hides).
// A caller with none of them (a viewer) gets "" and may set nothing.
func maxWritableVisibility(ctx context.Context) domain.Visibility {
	switch {
	case callerCan(ctx, domain.CapManageProjects):
		return domain.VisibilityOrg
	case callerCan(ctx, domain.CapWrite):
		return domain.VisibilityProject
	default:
		return ""
	}
}

// visibilityNotAllowedCode is the 403 code of a visibility wider than the
// caller's role may give (mayGiveVisibility). It is distinct from the
// generic "forbidden" of a role, scope or project refusal so a client can
// offer a narrower visibility; the status stays 403, so a client that maps
// by status is unaffected.
const visibilityNotAllowedCode = "visibility_not_allowed"

// writeVisibilityNotAllowed answers the refusal of a visibility the caller's
// role cannot give to what ("record", "takeaway", "session").
func writeVisibilityNotAllowed(w http.ResponseWriter, what string, v domain.Visibility) {
	writeErrorCode(w, http.StatusForbidden, visibilityNotAllowedCode, "your role cannot give a "+what+" visibility "+string(v))
}

// mayGiveVisibility reports whether the caller may give a record visibility v.
func mayGiveVisibility(ctx context.Context, v domain.Visibility) bool {
	max := maxWritableVisibility(ctx)
	if max == "" {
		return false
	}
	if v == domain.VisibilityPrivate && !callerCan(ctx, domain.CapReadOwnPrivate) {
		return false
	}
	return !v.Wider(max)
}

// createVisibility resolves the visibility of a create request and returns
// the context the store reads it from. An absent value takes the default
// (capped to what the caller may set, so an older client keeps working); an
// explicit value wider than the caller may set is refused with 403. It
// writes the error and returns false when refused.
func (a *API) createVisibility(w http.ResponseWriter, r *http.Request, raw *string) (context.Context, bool) {
	requested, err := domain.ParseVisibility("visibility", derefString(raw))
	if err != nil {
		a.writeError(w, r, err)
		return nil, false
	}
	ctx := r.Context()
	if requested == "" {
		requested, err = a.knowledgeVisibilityDefault(ctx)
		if err != nil {
			a.writeError(w, r, err)
			return nil, false
		}
		if max := maxWritableVisibility(ctx); max != "" && requested.Wider(max) {
			requested = max
		}
	}
	if !mayGiveVisibility(ctx, requested) {
		writeVisibilityNotAllowed(w, "record", requested)
		return nil, false
	}
	return ports.WithWriteVisibility(ctx, requested), true
}

// rejectUpdateVisibility refuses an update that names a visibility: PATCH
// keeps the stored visibility, and answering 200 would let a client believe
// it hid a record. It runs after the record was loaded and the caller was
// authorised, so a record the caller cannot see is still 404 first. It
// writes 400 and returns false when the field is present.
func (a *API) rejectUpdateVisibility(w http.ResponseWriter, r *http.Request, kind string, field visibilityField) bool {
	if !field.present {
		return true
	}
	a.writeError(w, r, domain.NewValidationError("visibility",
		"cannot be changed by an update; use POST /v1/records/"+kind+"/{id}/share"))
	return false
}

// visibilityField is the optional "visibility" of a knowledge request. It
// tells an absent key from an explicit null: an update refuses both null and
// a value, while a create treats null like an absent key.
type visibilityField struct {
	present bool
	value   *string
}

// UnmarshalJSON runs for every present key, null included.
func (f *visibilityField) UnmarshalJSON(data []byte) error {
	f.present = true
	return json.Unmarshal(data, &f.value)
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// requireRecordRead gates a read addressed by record id: the project ACL, or
// for an org record only the token's project allow-list. The store has
// already hidden private records the caller may not see. Unreadable is 404.
func (a *API) requireRecordRead(w http.ResponseWriter, r *http.Request, projectID string, visibility domain.Visibility) bool {
	if visibility.Effective() != domain.VisibilityOrg {
		_, ok := a.requireProject(w, r, projectID, levelRead)
		return ok
	}
	if !grantFrom(r.Context()).allowsProject(projectID) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return false
	}
	return true
}

// privateRead is one read of another user's private record.
type privateRead struct {
	Kind    string
	ID      string
	OwnerID string
}

// revisionAccessNotNeeded reports whether a revision listing may skip
// resolving each record's visibility and owner: the caller sees every
// project and every private record (no org rule, no filter) and no hook
// needs the owners of private revisions.
func (a *API) revisionAccessNotNeeded(view accessView) bool {
	return a.privateReadHook == nil && view.readsEverything()
}

// revisionPrivateReads collects the revisions of other users' private
// records among records (judged by the visibility and owner the store
// resolved).
func revisionPrivateReads(ctx context.Context, records []RevisionRecord) []privateRead {
	reader := ports.RecordReaderFromContext(ctx)
	if !reader.OthersPrivate {
		return nil
	}
	var reads []privateRead
	for _, record := range records {
		if knowledgeKinds[record.EntityKind] && reader.ReadsOthersPrivate(record.Visibility, record.Owner) {
			reads = append(reads, privateRead{Kind: record.EntityKind, ID: record.EntityID, OwnerID: record.Owner})
		}
	}
	return reads
}

// firstPrivateRevision is the index of the first revision of another user's
// private record in records (what revisionPrivateReads reports), or
// len(records) when there is none.
func firstPrivateRevision(ctx context.Context, records []RevisionRecord) int {
	reader := ports.RecordReaderFromContext(ctx)
	index := slices.IndexFunc(records, func(record RevisionRecord) bool {
		return knowledgeKinds[record.EntityKind] && reader.ReadsOthersPrivate(record.Visibility, record.Owner)
	})
	if index < 0 {
		return len(records)
	}
	return index
}

// eventPrivateReads is revisionPrivateReads for one live event. An event
// without a visibility counts as private, as in visibleEvent.
func eventPrivateReads(ctx context.Context, ev event) []privateRead {
	visibility := ev.visibility
	if visibility == "" {
		visibility = domain.VisibilityPrivate
	}
	if !knowledgeKinds[ev.EntityKind] || !ports.RecordReaderFromContext(ctx).ReadsOthersPrivate(visibility, ev.owner) {
		return nil
	}
	return []privateRead{{Kind: ev.EntityKind, ID: ev.EntityID, OwnerID: ev.owner}}
}

// notePrivateReads collects the reads of other users' private records among
// items and passes them to the access audit (allowPrivateReads). It returns
// false after writing the refusal when they may not be returned.
func notePrivateReads[T any](a *API, w http.ResponseWriter, r *http.Request, action privateReadAction, kind string, items []T, access func(T) (string, domain.Visibility, string)) bool {
	reader := ports.RecordReaderFromContext(r.Context())
	if !reader.OthersPrivate {
		return true
	}
	var reads []privateRead
	for _, item := range items {
		id, visibility, owner := access(item)
		if reader.ReadsOthersPrivate(visibility, owner) {
			reads = append(reads, privateRead{Kind: kind, ID: id, OwnerID: owner})
		}
	}
	return a.allowPrivateReads(w, r, action, reads)
}

func noteAccess(record NoteRecord) (string, domain.Visibility, string) {
	return record.ID, record.Visibility, record.CreatedBy
}

func decisionAccess(record DecisionRecord) (string, domain.Visibility, string) {
	return record.ID, record.Visibility, record.CreatedBy
}

func attemptAccess(record AttemptRecord) (string, domain.Visibility, string) {
	return record.ID, record.Visibility, record.CreatedBy
}

func handoffAccess(record HandoffRecord) (string, domain.Visibility, string) {
	return record.ID, record.Visibility, record.CreatedBy
}

// shareRecordRequest is the POST /v1/records/{kind}/{id}/share body.
// Revision is the record revision the caller read; zero uses the revision
// this request reads (still a compare-and-swap write).
type shareRecordRequest struct {
	Visibility string `json:"visibility"`
	Revision   int64  `json:"revision"`
}

// shareRecord changes a record's visibility (S4 §5). The owner may move its
// own record between private and project (records.share_own, write access to
// the project); an admin (projects.manage) may set any visibility on any
// record it can read, including narrowing another user's record. Every change
// is audited with the old and new value, never the content. A record the
// caller cannot read is 404; a record it can read but not share is 403.
func (a *API) shareRecord(w http.ResponseWriter, r *http.Request) {
	var body shareRecordRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	target, err := domain.ParseVisibility("visibility", body.Visibility)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if target == "" {
		a.writeError(w, r, domain.NewValidationError("visibility", "is required (private, project, org)"))
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	current, err := a.loadReviewRecord(r.Context(), kind, id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireRecordRead(w, r, current.ProjectID, current.Visibility) {
		return
	}
	if !a.allowShare(w, r, current, target) {
		return
	}
	expected, ok := reviewExpectedRevision(w, body.Revision, current.Revision)
	if !ok {
		return
	}
	from := current.Visibility.Effective()
	changed := from != target
	if changed {
		revision, err := a.store.SetRecordVisibility(r.Context(), kind, id, target, expected)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.audit(r, "", SecurityEvent{
			Action:     AuditRecordVisibility,
			EntityKind: kind,
			EntityID:   id,
			Detail: map[string]any{
				"projectId": current.ProjectID, "ownerId": current.OwnerID,
				"from": string(from), "to": string(target), "widened": target.Wider(from),
			},
		})
		a.publishRecord(revision, kind, id, "visibility", current.ProjectID, target, current.OwnerID)
	}
	a.writeReviewedRecord(w, r, kind, id, changed)
}

// allowShare decides whether the caller may move current to target. It writes
// 403 and returns false when refused.
func (a *API) allowShare(w http.ResponseWriter, r *http.Request, current reviewRecordShape, target domain.Visibility) bool {
	ctx := r.Context()
	if !mayGiveVisibility(ctx, target) {
		writeVisibilityNotAllowed(w, "record", target)
		return false
	}
	if !callerCan(ctx, domain.CapManageProjects) && !a.allowOwnerShare(w, r, current) {
		return false
	}
	// Validated only after the caller is known to be allowed, so a
	// non-owner learns nothing about the record's owner from a 400.
	if target == domain.VisibilityPrivate && current.OwnerID == "" {
		a.writeError(w, r, domain.NewValidationError("visibility", "a record without an owner cannot be private"))
		return false
	}
	return true
}

// allowOwnerShare is the owner's path of allowShare: its own record,
// records.share_own and write access to the project.
func (a *API) allowOwnerShare(w http.ResponseWriter, r *http.Request, current reviewRecordShape) bool {
	principal, _ := principalFrom(r.Context())
	if current.OwnerID == "" || current.OwnerID != principal.User.ID {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "only the record owner or an admin can change its visibility")
		return false
	}
	if !requireCapability(w, r, domain.CapShareOwn, "your role cannot share records") {
		return false
	}
	_, ok := a.requireProject(w, r, current.ProjectID, levelWrite)
	return ok
}
