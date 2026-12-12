package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestVisibilityWiderThanTheRoleIsVisibilityNotAllowed: on every route that
// checks the visibility a caller may give, a member asking for org gets 403
// with the code visibility_not_allowed (not the generic forbidden), and
// nothing is written; a refusal for another reason stays forbidden.
func TestVisibilityWiderThanTheRoleIsVisibilityNotAllowed(t *testing.T) {
	// Arrange: bob is a member with write access to the secret project and
	// owns a note and a takeaway there.
	f := newWP6Fixture(t, nil)
	bob := f.tokens["bob"]
	var note struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(f.do(t, http.MethodPost, "/v1/projects/secret/notes", map[string]any{"title": "Own note", "body": "Synthetic.", "visibility": "project"}, bob, http.StatusCreated), &note); err != nil {
		t.Fatal(err)
	}
	takeaway := agentTakeaway(t, "secret", "Share the cache", "native-v1", "claude")
	f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), bob, http.StatusCreated)
	proposal := promotionProposal("secret", "v1", domain.ProposalNote, "closed-issue")
	promotion := f.putProposal(t, "bob", proposal)
	org := "org"
	cases := []struct {
		name, method, path string
		body               map[string]any
	}{
		{"note create", http.MethodPost, "/v1/projects/secret/notes", map[string]any{"title": "Wide note", "body": "Synthetic.", "visibility": org}},
		{"decision create", http.MethodPost, "/v1/projects/secret/decisions", map[string]any{"title": "Wide decision", "visibility": org}},
		{"attempt create", http.MethodPost, "/v1/projects/secret/attempts", map[string]any{"title": "Wide attempt", "visibility": org}},
		{"handoff create", http.MethodPost, "/v1/projects/secret/handoffs", map[string]any{"summary": "Wide handoff", "visibility": org}},
		{"takeaway create", http.MethodPost, "/v1/takeaways", takeawayBody(agentTakeaway(t, "secret", "Wide takeaway", "native-v2", "claude"), org)},
		{"proposal promotion", http.MethodPost, promotion, map[string]any{"projectId": "secret", "visibility": org}},
		{"record share", http.MethodPost, "/v1/records/note/" + note.ID + "/share", map[string]any{"visibility": org}},
		{"takeaway share", http.MethodPost, "/v1/takeaways/" + takeaway.ID + "/share", map[string]any{"visibility": org}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			payload := f.do(t, tc.method, tc.path, tc.body, bob, http.StatusForbidden)
			// Assert
			requireErrorCode(t, payload, visibilityNotAllowedCode)
		})
	}
	// Nothing was promoted, and another reason for a 403 keeps its code:
	// alice may write to secret but does not own bob's note.
	f.do(t, http.MethodPost, promotion, map[string]any{"projectId": "secret"}, bob, http.StatusCreated)
	requireErrorCode(t, f.do(t, http.MethodPost, "/v1/records/note/"+note.ID+"/share", map[string]any{"visibility": "private"}, f.tokens["alice"], http.StatusForbidden), "forbidden")
}
