package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The client of POST /v1/proposals/{id}/promotion. Synthetic server only.

const promotionTestProposal = "proposal-gh-example-0123456789ab"

func promotionServer(t *testing.T, status int, body string, seen *map[string]any) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/proposals/"+promotionTestProposal+"/promotion" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if seen != nil {
			if err := json.NewDecoder(r.Body).Decode(seen); err != nil {
				t.Errorf("decode body: %v", err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	client, err := New(Config{BaseURL: server.URL, Token: policyTestToken})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestPromoteProposalSendsOnlyTheChoicesAndDecodesTheAnswer(t *testing.T) {
	// Arrange
	var body map[string]any
	client := promotionServer(t, http.StatusCreated, `{"proposal":{"id":"`+promotionTestProposal+`","projectId":"demo","status":"promoted","promotedRecordId":"decision_0123"},"record":{"kind":"decision","id":"decision_0123","projectId":"demo"},"already":false}`, &body)
	// Act
	outcome, err := client.PromoteProposal(context.Background(), ports.ProposalPromotionRequest{
		ProjectID: "demo", ProposalID: promotionTestProposal, As: domain.ProposalDecision, Status: domain.DecisionAccepted, Force: true,
	})
	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if outcome.RecordKind != domain.ProposalDecision || outcome.RecordID != "decision_0123" || outcome.Already ||
		outcome.Proposal.PromotedRecordID != "decision_0123" {
		t.Fatalf("outcome = %+v", outcome)
	}
	want := map[string]any{"projectId": "demo", "as": "decision", "status": "accepted", "force": true}
	if len(body) != len(want) {
		t.Fatalf("body = %v, want %v", body, want)
	}
	for key, value := range want {
		if body[key] != value {
			t.Fatalf("body[%s] = %v, want %v", key, body[key], value)
		}
	}
}

func TestPromoteProposalErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		is     []error
		code   string
	}{
		{"older server: plain 404", http.StatusNotFound, `404 page not found`, []error{ports.ErrProposalPromotionUnsupported, domain.ErrNotFound}, ""},
		{"older server: plain 405", http.StatusMethodNotAllowed, `Method Not Allowed`, []error{ports.ErrProposalPromotionUnsupported}, ""},
		{"new server: JSON 404 for the proposal", http.StatusNotFound, `{"error":{"code":"not_found","message":"proposal not found"}}`, []error{domain.ErrNotFound}, "not_found"},
		{"new server: JSON 405", http.StatusMethodNotAllowed, `{"error":{"code":"method_not_allowed","message":"no"}}`, nil, "method_not_allowed"},
		{"claimed", http.StatusConflict, `{"error":{"code":"proposal_claimed","message":"held"}}`, []error{domain.ErrConflict}, ""},
		{"duplicate", http.StatusConflict, `{"error":{"code":"duplicate_record","message":"note_1 holds the same text"}}`, []error{domain.ErrDuplicate}, ""},
		{"imported elsewhere", http.StatusConflict, `{"error":{"code":"proposal_imported_elsewhere","message":"x"}}`, []error{domain.ErrConflict, ports.ErrImportedElsewhere}, ""},
		{"stale", http.StatusConflict, `{"error":{"code":"proposal_stale","message":"stale"}}`, []error{domain.ErrConflict}, "proposal_stale"},
		{"idea", http.StatusUnprocessableEntity, `{"error":{"code":"proposal_kind_unsupported","message":"idea"}}`, nil, "proposal_kind_unsupported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := promotionServer(t, tc.status, tc.body, nil)
			_, err := client.PromoteProposal(context.Background(), ports.ProposalPromotionRequest{ProjectID: "demo", ProposalID: promotionTestProposal})
			if err == nil {
				t.Fatal("no error")
			}
			for _, target := range tc.is {
				if !errors.Is(err, target) {
					t.Fatalf("err = %v, want it to wrap %v", err, target)
				}
			}
			if errors.Is(err, ports.ErrProposalPromotionUnsupported) != strings.HasPrefix(tc.name, "older server") {
				t.Fatalf("err = %v: fallback marker wrong", err)
			}
			if tc.code != "" && ErrorCode(err) != tc.code {
				t.Fatalf("code = %q, want %q", ErrorCode(err), tc.code)
			}
		})
	}
}
