package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

type promotionAnswerBody struct {
	Proposal struct {
		domain.Proposal
		OwnerID string `json:"ownerId"`
	} `json:"proposal"`
	Record struct {
		Kind       domain.ProposalKind `json:"kind"`
		ID         string              `json:"id"`
		ProjectID  string              `json:"projectId"`
		Reviewed   bool                `json:"reviewed"`
		Visibility domain.Visibility   `json:"visibility"`
	} `json:"record"`
	Already       bool `json:"already"`
	RecordMissing bool `json:"recordMissing"`
}

func decodePromotion(t *testing.T, payload []byte) promotionAnswerBody {
	t.Helper()
	var body promotionAnswerBody
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode promotion: %v; %s", err, payload)
	}
	return body
}

// putProposal stores proposal as login's and returns the promotion path.
func (f wp6Fixture) putProposal(t *testing.T, login string, proposal domain.Proposal) string {
	t.Helper()
	f.do(t, http.MethodPut, "/v1/proposals/"+proposal.ID, proposal, f.tokens[login], http.StatusOK)
	return "/v1/proposals/" + proposal.ID + "/promotion"
}

func promotionProposal(projectID, external string, kind domain.ProposalKind, rule string) domain.Proposal {
	proposal := domain.Proposal{
		SchemaVersion: domain.ProposalSchemaVersion, ProjectID: projectID, Kind: kind,
		Rule: rule, Confidence: 0.8, ConnectionID: "gh-example", ExternalID: "example/repo#" + external,
		Title: "Adopt a retry budget " + external, Body: "Synthetic proposal " + external + ".",
		Sections: []domain.ProposalSection{{Heading: "Context", Body: "Retries hide outages."}, {Heading: "Evidence", Body: "Issue thread."}},
		Status:   domain.ProposalPending,
	}
	proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
	proposal.PayloadHash = proposal.ComputePayloadHash()
	return proposal
}

func TestPromotionBuildsTheRecordOnTheServerAndIsIdempotent(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	proposal := promotionProposal("secret", "p1", domain.ProposalDecision, "closed-issue")
	path := f.putProposal(t, "bob", proposal)
	// Act
	created := decodePromotion(t, f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "status": "accepted"}, f.tokens["bob"], http.StatusCreated))
	replay := decodePromotion(t, f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret"}, f.tokens["bob"], http.StatusOK))
	// Assert: the record is the shared mapping, owned by the caller, and
	// the proposal points at it.
	if created.Record.Kind != domain.ProposalDecision || created.Record.ProjectID != "secret" || created.Already {
		t.Fatalf("created = %+v", created)
	}
	if created.Proposal.Status != domain.ProposalPromoted || created.Proposal.PromotedRecordID != created.Record.ID {
		t.Fatalf("proposal = %+v", created.Proposal)
	}
	if !created.Record.Reviewed || created.Record.Visibility == "" || !replay.Record.Reviewed || replay.Record.Visibility != created.Record.Visibility {
		t.Fatalf("record review state: created %+v, replay %+v", created.Record, replay.Record)
	}
	if !replay.Already || replay.Record.ID != created.Record.ID || replay.RecordMissing {
		t.Fatalf("replay = %+v, want the same record", replay)
	}
	var stored DecisionRecord
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/decisions/"+created.Record.ID, nil, f.tokens["bob"], http.StatusOK), &stored); err != nil {
		t.Fatal(err)
	}
	want, _ := domain.BuildProposalRecord(proposal, domain.ProposalDecision, domain.DecisionAccepted, proposal.Title)
	if stored.Title != want.Decision.Title || stored.Context != want.Decision.Context || stored.Status != domain.DecisionAccepted ||
		len(stored.Evidence) != 1 || stored.Evidence[0] != want.Decision.Evidence[0] {
		t.Fatalf("stored decision = %+v, want the mapping %+v", stored.Decision, *want.Decision)
	}
	if stored.Provenance.Origin != domain.OriginConnector || !stored.Provenance.Reviewed || stored.Provenance.Trust != domain.TrustStated {
		t.Fatalf("provenance = %+v", stored.Provenance)
	}
	if stored.CreatedBy != f.users["bob"].ID {
		t.Fatalf("createdBy = %q, want bob", stored.CreatedBy)
	}
}

func TestPromotionOfAnImportedMemoryStaysUnreviewed(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	proposal := promotionProposal("secret", "m1", domain.ProposalNote, domain.ProposalRuleMemory)
	path := f.putProposal(t, "bob", proposal)
	// Act
	created := decodePromotion(t, f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "visibility": "private"}, f.tokens["bob"], http.StatusCreated))
	replay := decodePromotion(t, f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret"}, f.tokens["bob"], http.StatusOK))
	// Assert: the answer says the import stays unreviewed.
	if created.Record.Reviewed || created.Record.Visibility != domain.VisibilityPrivate || replay.Record.Reviewed || replay.Record.Visibility != domain.VisibilityPrivate {
		t.Fatalf("answer records: created %+v, replay %+v; want unreviewed and private", created.Record, replay.Record)
	}
	var stored NoteRecord
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/notes/"+created.Record.ID, nil, f.tokens["bob"], http.StatusOK), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Provenance.Origin != domain.OriginImport || stored.Provenance.Reviewed || !stored.Provenance.Quarantined() {
		t.Fatalf("provenance = %+v, want an unreviewed import", stored.Provenance)
	}
	if stored.Visibility != domain.VisibilityPrivate {
		t.Fatalf("visibility = %q, want private", stored.Visibility)
	}
	want, _ := domain.BuildProposalRecord(proposal, domain.ProposalNote, domain.DecisionProposed, proposal.Title)
	if stored.Body != want.Note.Body {
		t.Fatalf("body = %q, want %q", stored.Body, want.Note.Body)
	}
}

func TestPromotionAccessMatchesTheOtherProposalRoutes(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	proposal := promotionProposal("secret", "a1", domain.ProposalNote, "closed-issue")
	path := f.putProposal(t, "bob", proposal)
	body := map[string]any{"projectId": "secret"}
	readOnly := createScopedToken(t, f.store, f.users["bob"].ID, domain.RoleMember, domain.TokenScopeRead)
	// Act + Assert: a viewer and a read-only token are 403; another user's
	// proposal is 404 for a member and an admin alike (writes address the
	// caller's own zone); a client field is refused.
	f.do(t, http.MethodPost, path, body, f.tokens["vera"], http.StatusForbidden)
	f.do(t, http.MethodPost, path, body, readOnly, http.StatusForbidden)
	f.do(t, http.MethodPost, path, body, f.tokens["alice"], http.StatusNotFound)
	f.do(t, http.MethodPost, path, body, f.admin, http.StatusNotFound)
	f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "title": "client text"}, f.tokens["bob"], http.StatusBadRequest)
	f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "unknownField": true}, f.tokens["bob"], http.StatusBadRequest)
	f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "provenance": map[string]any{"reviewed": true}}, f.tokens["bob"], http.StatusBadRequest)
	f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "status": "accepted"}, f.tokens["bob"], http.StatusBadRequest)
	f.do(t, http.MethodPost, path, map[string]any{}, f.tokens["bob"], http.StatusBadRequest)
	f.do(t, http.MethodPost, path, map[string]any{"projectId": "open"}, f.tokens["bob"], http.StatusNotFound)
	f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "visibility": "org"}, f.tokens["bob"], http.StatusForbidden)
	f.do(t, http.MethodPost, path, nil, "", http.StatusUnauthorized)
	f.do(t, http.MethodPost, path, body, f.tokens["bob"], http.StatusCreated)
}

func TestPromotionRefusals(t *testing.T) {
	f := newWP6Fixture(t, nil)
	body := map[string]any{"projectId": "secret"}
	t.Run("dismissed", func(t *testing.T) {
		proposal := promotionProposal("secret", "r1", domain.ProposalNote, "closed-issue")
		path := f.putProposal(t, "bob", proposal)
		f.do(t, http.MethodPost, "/v1/proposals/"+proposal.ID+"/reject", map[string]any{"projectId": "secret"}, f.tokens["bob"], http.StatusOK)
		requireErrorCode(t, f.do(t, http.MethodPost, path, body, f.tokens["bob"], http.StatusConflict), proposalDismissedCode)
	})
	t.Run("stale without force", func(t *testing.T) {
		proposal := promotionProposal("secret", "r2", domain.ProposalNote, "closed-issue")
		path := f.putProposal(t, "bob", proposal)
		f.do(t, http.MethodPost, "/v1/proposals/"+proposal.ID+"/status", map[string]any{"projectId": "secret", "status": "stale"}, f.tokens["bob"], http.StatusOK)
		requireErrorCode(t, f.do(t, http.MethodPost, path, body, f.tokens["bob"], http.StatusConflict), proposalStaleCode)
		f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "force": true}, f.tokens["bob"], http.StatusCreated)
	})
	t.Run("idea", func(t *testing.T) {
		proposal := promotionProposal("secret", "r3", domain.ProposalNote, "closed-issue")
		path := f.putProposal(t, "bob", proposal)
		requireErrorCode(t, f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "as": "idea"}, f.tokens["bob"], http.StatusUnprocessableEntity), proposalKindUnsupportedCode)
	})
	t.Run("claimed by another client", func(t *testing.T) {
		proposal := promotionProposal("secret", "r4", domain.ProposalNote, "closed-issue")
		path := f.putProposal(t, "bob", proposal)
		var claim struct {
			Claim string `json:"claim"`
		}
		if err := json.Unmarshal(f.do(t, http.MethodPost, "/v1/proposals/"+proposal.ID+"/claim", body, f.tokens["bob"], http.StatusOK), &claim); err != nil {
			t.Fatal(err)
		}
		requireErrorCode(t, f.do(t, http.MethodPost, path, body, f.tokens["bob"], http.StatusConflict), proposalClaimedCode)
		f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "claim": claim.Claim}, f.tokens["bob"], http.StatusCreated)
	})
	t.Run("exact duplicate", func(t *testing.T) {
		proposal := promotionProposal("secret", "r5", domain.ProposalNote, "closed-issue")
		path := f.putProposal(t, "bob", proposal)
		want, _ := domain.BuildProposalRecord(proposal, domain.ProposalNote, "", proposal.Title)
		existing := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
			map[string]any{"title": want.Note.Title, "body": want.Note.Body, "visibility": "project"}, f.tokens["alice"], http.StatusCreated))
		payload := f.do(t, http.MethodPost, path, body, f.tokens["bob"], http.StatusConflict)
		requireErrorCode(t, payload, proposalDuplicateCode)
		if got := refusalRecord(t, payload); got == nil || got.ID != existing || got.Kind != domain.ProposalNote || got.ProjectID != "secret" {
			t.Fatalf("duplicate details = %+v, want note %s of secret", got, existing)
		}
		f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "allowDuplicate": true}, f.tokens["bob"], http.StatusCreated)
	})
	t.Run("memory imported elsewhere", func(t *testing.T) {
		first := promotionProposal("open", "r6", domain.ProposalNote, domain.ProposalRuleMemory)
		promoted := decodePromotion(t, f.do(t, http.MethodPost, f.putProposal(t, "bob", first), map[string]any{"projectId": "open"}, f.tokens["bob"], http.StatusCreated))
		second := promotionProposal("secret", "r6", domain.ProposalNote, domain.ProposalRuleMemory)
		second.ConnectionID = "gh-other"
		second.ID = domain.ProposalID(second.ProjectID, second.ConnectionID, second.ExternalID)
		second.Title = "Another title"
		second.PayloadHash = second.ComputePayloadHash()
		path := f.putProposal(t, "bob", second)
		payload := f.do(t, http.MethodPost, path, body, f.tokens["bob"], http.StatusConflict)
		requireErrorCode(t, payload, proposalImportedElsewhereCode)
		if got := refusalRecord(t, payload); got == nil || got.ID != promoted.Record.ID || got.Kind != domain.ProposalNote || got.ProjectID != "open" {
			t.Fatalf("imported-elsewhere details = %+v, want note %s of open", got, promoted.Record.ID)
		}
		f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret", "allowDuplicate": true}, f.tokens["bob"], http.StatusCreated)
	})
	t.Run("a record the caller cannot read is not named", func(t *testing.T) {
		// bob promotes a memory into secret, then loses secret.
		first := promotionProposal("secret", "r7", domain.ProposalNote, domain.ProposalRuleMemory)
		f.do(t, http.MethodPost, f.putProposal(t, "bob", first), body, f.tokens["bob"], http.StatusCreated)
		f.do(t, http.MethodDelete, "/v1/projects/secret/members/bob", nil, f.admin, http.StatusNoContent)
		t.Cleanup(func() {
			f.do(t, http.MethodPut, "/v1/projects/secret/members/bob", map[string]any{"role": "member"}, f.admin, http.StatusCreated)
		})
		f.do(t, http.MethodGet, "/v1/projects/secret", nil, f.tokens["bob"], http.StatusNotFound)
		second := promotionProposal("open", "r7", domain.ProposalNote, domain.ProposalRuleMemory)
		second.ConnectionID = "gh-other"
		second.ID = domain.ProposalID(second.ProjectID, second.ConnectionID, second.ExternalID)
		second.PayloadHash = second.ComputePayloadHash()
		payload := f.do(t, http.MethodPost, f.putProposal(t, "bob", second), map[string]any{"projectId": "open"}, f.tokens["bob"], http.StatusConflict)
		requireErrorCode(t, payload, proposalImportedElsewhereCode)
		if got := refusalRecord(t, payload); got != nil {
			t.Fatalf("details name %+v, a record bob cannot read", got)
		}
	})
}

// refusalRecord decodes error.details.record of an error answer (nil when
// absent).
func refusalRecord(t *testing.T, payload []byte) *promotedRecordRef {
	t.Helper()
	var envelope struct {
		Error struct {
			Details *struct {
				Record *promotedRecordRef `json:"record"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		t.Fatalf("decode error: %v; %s", err, payload)
	}
	if envelope.Error.Details == nil {
		return nil
	}
	return envelope.Error.Details.Record
}

func (s *faultStore) PromoteProposal(ctx context.Context, ownerID, id, claim string, plan ports.ProposalPromotionPlan) (ports.ServerProposalPromotion, error) {
	if hook := s.beforePromote.Load(); hook != nil {
		(*hook)(ctx, ownerID, id)
	}
	return s.MemoryStore.PromoteProposal(ctx, ownerID, id, claim, plan)
}

// TestPromotionRefusesAProposalChangedAfterTheCheck: a proposal rewritten
// between the precheck (duplicate scan) and the transaction is refused with
// proposal_changed and nothing is written.
func TestPromotionRefusesAProposalChangedAfterTheCheck(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	proposal := promotionProposal("secret", "c1", domain.ProposalNote, "closed-issue")
	path := f.putProposal(t, "bob", proposal)
	hook := func(ctx context.Context, ownerID, id string) {
		_, _ = f.faults.MemoryStore.WriteProposal(ctx, ownerID, id, "", func(current *domain.Proposal) (domain.Proposal, bool, error) {
			next := *current
			next.Body = "Rewritten by a refresh."
			next.PayloadHash = next.ComputePayloadHash()
			return next, true, nil
		})
	}
	f.faults.beforePromote.Store(&hook)
	// Act
	payload := f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret"}, f.tokens["bob"], http.StatusConflict)
	f.faults.beforePromote.Store(nil)
	// Assert
	requireErrorCode(t, payload, proposalChangedCode)
	stored, err := f.store.GetProposal(ports.WithRecordReader(context.Background(), domain.SystemReader()), f.users["bob"].ID, proposal.ID)
	if err != nil || stored.StatusOrPending() != domain.ProposalPending || stored.PromotedRecordID != "" {
		t.Fatalf("proposal after the refusal = %+v, %v; want it pending", stored.Proposal, err)
	}
	// The retry promotes the rewritten proposal.
	f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret"}, f.tokens["bob"], http.StatusCreated)
}

// TestPromotionReplayReportsAMissingRecord: the replay of a promotion whose
// record was deleted, or no longer lies in the proposal's project, answers
// 200 with recordMissing and writes nothing.
func TestPromotionReplayReportsAMissingRecord(t *testing.T) {
	f := newWP6Fixture(t, nil)
	cases := []struct {
		name string
		lose func(t *testing.T, id string)
	}{
		{"deleted", func(t *testing.T, id string) {
			f.do(t, http.MethodDelete, "/v1/notes/"+id, nil, f.tokens["bob"], http.StatusNoContent)
		}},
		{"moved to another project", func(t *testing.T, id string) {
			f.store.mu.Lock()
			defer f.store.mu.Unlock()
			note := f.store.notes[id]
			note.ProjectID = "public"
			f.store.notes[id] = note
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			proposal := promotionProposal("secret", fmt.Sprintf("m%d", i), domain.ProposalNote, "closed-issue")
			path := f.putProposal(t, "bob", proposal)
			created := decodePromotion(t, f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret"}, f.tokens["bob"], http.StatusCreated))
			tc.lose(t, created.Record.ID)
			// Act
			replay := decodePromotion(t, f.do(t, http.MethodPost, path, map[string]any{"projectId": "secret"}, f.tokens["bob"], http.StatusOK))
			// Assert
			if !replay.Already || !replay.RecordMissing || replay.Record.ID != created.Record.ID || replay.Record.Reviewed || replay.Record.Visibility != "" {
				t.Fatalf("replay = %+v, want the record named and reported missing", replay)
			}
		})
	}
}
