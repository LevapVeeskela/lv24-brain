package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Proposals on the server (S4 §8). A proposal is owned by a user and never
// shared: in server mode this table replaces the machine-local proposals
// folder. A caller lists and changes its own proposals; an admin reads
// another user's proposals (?user=) through the access audit, but never
// writes them. The write rules are the file store's (domain.PlanProposal*).

const maxProposalReasonBytes = 500

// proposalWriteRequest is the body of the proposal state changes. Project is
// required: it is the project the caller must be able to write.
type proposalWriteRequest struct {
	ProjectID string                `json:"projectId"`
	Status    domain.ProposalStatus `json:"status,omitempty"`
	RecordID  string                `json:"recordId,omitempty"`
	Reason    string                `json:"reason,omitempty"`
	Until     time.Time             `json:"until,omitzero"`
	// Claim is the caller's promotion claim (POST .../claim), when it holds
	// one: a state change of a proposal another process claims is 409.
	Claim string `json:"claim,omitempty"`
}

const (
	// proposalClaimLease is how long a promotion claim holds without a
	// release: a crashed promoter blocks the proposal at most this long.
	proposalClaimLease = 2 * time.Minute
	// proposalClaimedCode answers a claim or a write refused because
	// another process holds the promotion claim.
	proposalClaimedCode = "proposal_claimed"
)

func proposalAccess(proposal ports.ServerProposal) (string, domain.Visibility, string) {
	return proposal.ID, domain.VisibilityPrivate, proposal.OwnerID
}

// proposalOwner resolves the owner a read addresses: the caller, or the user
// named by ?user= for a caller that reads other users' private records. A
// member naming another user is 403.
func proposalOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	principal, ok := principalFrom(r.Context())
	if !ok {
		writeAuthError(w)
		return "", false
	}
	user := userQuery(r, "user", principal.User.ID)
	// createdBy is the owner filter of every list (me or a user id); a
	// proposal list always reads one owner's zone, so it is user= by
	// another name. Both given and different is refused.
	if createdBy := strings.TrimSpace(queryString(r, "createdBy")); createdBy != "" {
		if createdBy == createdByMe {
			createdBy = principal.User.ID
		}
		if user != "" && user != createdBy {
			writeErrorCode(w, http.StatusBadRequest, "invalid_argument", "createdBy names another user than user")
			return "", false
		}
		user = createdBy
	}
	if user == "" || user == principal.User.ID {
		return principal.User.ID, true
	}
	if !ports.RecordReaderFromContext(r.Context()).OthersPrivate {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "only an admin can read another user's proposals")
		return "", false
	}
	return user, true
}

// listProposals serves GET /v1/proposals?project=.
func (a *API) listProposals(w http.ResponseWriter, r *http.Request) {
	filter, err := proposalFilter(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if _, ok := a.requireProject(w, r, filter.ProjectID, levelRead); !ok {
		return
	}
	owner, ok := proposalOwner(w, r)
	if !ok {
		return
	}
	filter.OwnerID = owner
	items, err := a.store.ListProposals(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !notePrivateReads(a, w, r, privateReadList, "proposal", items, proposalAccess) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// proposalFilter parses GET /v1/proposals.
func proposalFilter(r *http.Request) (ports.ServerProposalFilter, error) {
	limit, offset := limitOffset(r)
	filter := ports.ServerProposalFilter{
		ProjectID:    queryString(r, "project"),
		Kind:         domain.ProposalKind(queryString(r, "kind")),
		ConnectionID: queryString(r, "connection"),
		Rule:         queryString(r, "rule"),
		Limit:        clampProgramLimit(limit),
		Offset:       max(offset, 0),
	}
	if filter.ProjectID == "" {
		return filter, domain.NewValidationError("project", "is required")
	}
	for _, raw := range splitQuery(r, "status") {
		status := domain.ProposalStatus(raw)
		if !status.Valid() {
			return filter, domain.NewValidationError("status", fmt.Sprintf("unknown status %q", raw))
		}
		filter.Statuses = append(filter.Statuses, status)
	}
	if filter.Kind != "" && !filter.Kind.Valid() {
		return filter, domain.NewValidationError("kind", fmt.Sprintf("unknown kind %q", filter.Kind))
	}
	return filter, nil
}

// getProposal serves GET /v1/proposals/{id}?project=.
func (a *API) getProposal(w http.ResponseWriter, r *http.Request) {
	projectID := queryString(r, "project")
	if projectID == "" {
		a.writeError(w, r, domain.NewValidationError("project", "is required"))
		return
	}
	if _, ok := a.requireProject(w, r, projectID, levelRead); !ok {
		return
	}
	owner, ok := proposalOwner(w, r)
	if !ok {
		return
	}
	proposal, err := a.store.GetProposal(r.Context(), owner, r.PathValue("id"))
	if err == nil && proposal.ProjectID != projectID {
		err = domain.ErrNotFound
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !notePrivateReads(a, w, r, privateReadDetail, "proposal", []ports.ServerProposal{proposal}, proposalAccess) {
		return
	}
	writeJSON(w, http.StatusOK, proposal)
}

// putProposal serves PUT /v1/proposals/{id}: ports.ProposalStore.Put in the
// caller's own zone.
func (a *API) putProposal(w http.ResponseWriter, r *http.Request) {
	var proposal domain.Proposal
	if err := a.decodeJSON(w, r, &proposal); err != nil {
		a.writeError(w, r, err)
		return
	}
	proposal, err := prepareProposalPut(proposal, r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if _, ok := a.requireProject(w, r, proposal.ProjectID, levelWrite); !ok {
		return
	}
	a.writeOwnProposal(w, r, proposal.ID, "", domain.PlanProposalPut(proposal, a.cfg.Now().UTC()))
}

// prepareProposalPut fills the defaults of a Put and validates it (the file
// store's Put preamble).
func prepareProposalPut(proposal domain.Proposal, pathID string) (domain.Proposal, error) {
	if proposal.SchemaVersion == 0 {
		proposal.SchemaVersion = domain.ProposalSchemaVersion
	}
	if proposal.Status == "" {
		proposal.Status = domain.ProposalPending
	}
	if proposal.Status != domain.ProposalPending {
		return proposal, domain.NewValidationError("proposal.status", "Put only writes pending proposals; use the status routes for promotion or dismissal")
	}
	if proposal.Confidence == 0 {
		proposal.Confidence = 0
	}
	idFilled := false
	if proposal.ID == "" {
		proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
		idFilled = true
	}
	if proposal.ID != pathID {
		return proposal, domain.NewValidationError("proposal.id", "must match the path")
	}
	if idFilled || proposal.PayloadHash == "" {
		proposal.PayloadHash = proposal.ComputePayloadHash()
	}
	return proposal, proposal.Validate()
}

// writeOwnProposal runs plan in the caller's own proposal zone.
func (a *API) writeOwnProposal(w http.ResponseWriter, r *http.Request, id, claim string, plan domain.ProposalPlan) {
	if err := domain.ValidateProposalID("proposal.id", id); err != nil {
		a.writeError(w, r, err)
		return
	}
	principal, _ := principalFrom(r.Context())
	stored, err := a.store.WriteProposal(r.Context(), principal.User.ID, id, claim, plan)
	if errors.Is(err, ports.ErrProposalClaimed) {
		writeProposalClaimed(w)
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stored)
}

// decodeProposalWrite reads a state change body and checks the project. It
// writes the error and returns false when refused.
func (a *API) decodeProposalWrite(w http.ResponseWriter, r *http.Request) (proposalWriteRequest, bool) {
	var body proposalWriteRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return body, false
	}
	if strings.TrimSpace(body.ProjectID) == "" {
		a.writeError(w, r, domain.NewValidationError("projectId", "is required"))
		return body, false
	}
	if len(body.Reason) > maxProposalReasonBytes {
		a.writeError(w, r, domain.NewValidationError("reason", fmt.Sprintf("must be at most %d bytes", maxProposalReasonBytes)))
		return body, false
	}
	_, ok := a.requireProject(w, r, body.ProjectID, levelWrite)
	return body, ok
}

// inProject wraps plan so a proposal of another project answers 404.
func inProject(projectID string, plan domain.ProposalPlan) domain.ProposalPlan {
	return func(current *domain.Proposal) (domain.Proposal, bool, error) {
		if current != nil && current.ProjectID != projectID {
			return domain.Proposal{}, false, domain.ErrNotFound
		}
		return plan(current)
	}
}

// requireVisibleRecord checks that recordID is a record of projectID the
// caller can see (a promotion must name a real record). A missing or hidden
// record is the same 404.
func (a *API) requireVisibleRecord(w http.ResponseWriter, r *http.Request, projectID, recordID string) bool {
	if err := domain.ValidateRecordReference("recordId", recordID); err != nil {
		a.writeError(w, r, err)
		return false
	}
	refs, err := a.store.LookupRecords(r.Context(), projectID, []string{recordID})
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	if _, found := refs[recordID]; !found {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return false
	}
	return true
}

// promoteProposal serves POST /v1/proposals/{id}/promote: it records that
// the proposal became the record recordId (the client created the record
// with the caller as owner, so owner, visibility and provenance are the
// record's own).
func (a *API) promoteProposal(w http.ResponseWriter, r *http.Request) {
	body, ok := a.decodeProposalWrite(w, r)
	if !ok || !a.requireVisibleRecord(w, r, body.ProjectID, body.RecordID) {
		return
	}
	plan := domain.PlanProposalStatus(domain.ProposalPromoted, body.RecordID, a.cfg.Now().UTC())
	a.writeOwnProposal(w, r, r.PathValue("id"), body.Claim, inProject(body.ProjectID, plan))
}

// rejectProposal serves POST /v1/proposals/{id}/reject (dismiss with reason).
func (a *API) rejectProposal(w http.ResponseWriter, r *http.Request) {
	body, ok := a.decodeProposalWrite(w, r)
	if !ok {
		return
	}
	plan := domain.PlanProposalDismiss(body.Reason, a.cfg.Now().UTC())
	a.writeOwnProposal(w, r, r.PathValue("id"), body.Claim, inProject(body.ProjectID, plan))
}

// setProposalStatus serves POST /v1/proposals/{id}/status
// (ports.ProposalStore.SetStatus).
func (a *API) setProposalStatus(w http.ResponseWriter, r *http.Request) {
	body, ok := a.decodeProposalWrite(w, r)
	if !ok {
		return
	}
	if !body.Status.Valid() {
		a.writeError(w, r, domain.NewValidationError("status", fmt.Sprintf("unknown status %q", body.Status)))
		return
	}
	if body.Status == domain.ProposalPromoted && body.RecordID != "" && !a.requireVisibleRecord(w, r, body.ProjectID, body.RecordID) {
		return
	}
	plan := domain.PlanProposalStatus(body.Status, body.RecordID, a.cfg.Now().UTC())
	a.writeOwnProposal(w, r, r.PathValue("id"), body.Claim, inProject(body.ProjectID, plan))
}

// snoozeProposal serves POST /v1/proposals/{id}/snooze; a zero until clears.
func (a *API) snoozeProposal(w http.ResponseWriter, r *http.Request) {
	body, ok := a.decodeProposalWrite(w, r)
	if !ok {
		return
	}
	plan := domain.PlanProposalSnooze(body.Until, a.cfg.Now().UTC())
	a.writeOwnProposal(w, r, r.PathValue("id"), body.Claim, inProject(body.ProjectID, plan))
}

// reopenProposal serves POST /v1/proposals/{id}/reopen: a promoted proposal
// whose record is recordId goes back to pending.
func (a *API) reopenProposal(w http.ResponseWriter, r *http.Request) {
	body, ok := a.decodeProposalWrite(w, r)
	if !ok {
		return
	}
	plan := domain.PlanProposalReopen(body.RecordID, a.cfg.Now().UTC())
	a.writeOwnProposal(w, r, r.PathValue("id"), body.Claim, inProject(body.ProjectID, plan))
}

func writeProposalClaimed(w http.ResponseWriter) {
	writeErrorCode(w, http.StatusConflict, proposalClaimedCode,
		"another process is promoting this proposal; retry when it finished")
}

// claimProposal serves POST /v1/proposals/{id}/claim: the compare-and-set
// promotion claim of one of the caller's proposals. It answers the claim
// token and its expiry; another unexpired claim is 409 proposal_claimed. A
// client claims before it creates the record and releases afterwards, so
// two concurrent promotions cannot both create one.
func (a *API) claimProposal(w http.ResponseWriter, r *http.Request) {
	body, ok := a.decodeProposalWrite(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := domain.ValidateProposalID("proposal.id", id); err != nil {
		a.writeError(w, r, err)
		return
	}
	token := body.Claim
	if token == "" {
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			a.writeError(w, r, fmt.Errorf("proposal claim: %w", err))
			return
		}
		token = hex.EncodeToString(raw)
	}
	until := a.cfg.Now().UTC().Add(proposalClaimLease).Truncate(time.Second)
	principal, _ := principalFrom(r.Context())
	err := a.store.ClaimProposal(r.Context(), principal.User.ID, body.ProjectID, id, token, until)
	if errors.Is(err, ports.ErrProposalClaimed) {
		writeProposalClaimed(w)
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"claim": token, "until": until})
}

// releaseProposal serves POST /v1/proposals/{id}/release: it clears the
// caller's claim; another claim, or none, is left alone (204 either way).
func (a *API) releaseProposal(w http.ResponseWriter, r *http.Request) {
	body, ok := a.decodeProposalWrite(w, r)
	if !ok {
		return
	}
	if body.Claim == "" {
		a.writeError(w, r, domain.NewValidationError("claim", "is required"))
		return
	}
	principal, _ := principalFrom(r.Context())
	if err := a.store.ReleaseProposal(r.Context(), principal.User.ID, r.PathValue("id"), body.Claim); err != nil {
		a.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
