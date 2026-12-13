package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Codes of POST /v1/proposals/{id}/promotion the client turns into domain
// errors.
const (
	promotionDuplicateCode         = "duplicate_record"
	promotionImportedElsewhereCode = "proposal_imported_elsewhere"
)

type promotionAnswer struct {
	Proposal domain.Proposal `json:"proposal"`
	Record   struct {
		Kind domain.ProposalKind `json:"kind"`
		ID   string              `json:"id"`
	} `json:"record"`
	Already       bool `json:"already"`
	RecordMissing bool `json:"recordMissing"`
}

// The client is the proposal store of server mode (bootstrap wires it
// directly, with no wrapper), so brain promote finds the one-call route.
var _ ports.ProposalPromoter = (*Client)(nil)

// PromoteProposal promotes one of the caller's proposals on the server in one
// call (ports.ProposalPromoter): the server builds the record from the
// proposal it stores and writes it with the promoted mark in one
// transaction. The server has no capability list to ask, so the route is
// detected by its answer: a server that predates it (0.32 and older) answers
// the router's plain 404 (or 405), with no JSON error envelope, and the error wraps
// ports.ErrProposalPromotionUnsupported. A server that has the route answers
// every refusal, 404 and 405 included, with a JSON error code: that error is
// returned as is and nothing falls back.
func (c *Client) PromoteProposal(ctx context.Context, request ports.ProposalPromotionRequest) (ports.ProposalPromotionOutcome, error) {
	if err := domain.ValidateProposalID("proposal.id", request.ProposalID); err != nil {
		return ports.ProposalPromotionOutcome{}, err
	}
	body := map[string]any{"projectId": request.ProjectID}
	if request.As != "" {
		body["as"] = request.As
	}
	if request.Status != "" {
		body["status"] = request.Status
	}
	if request.Force {
		body["force"] = true
	}
	if request.AllowDuplicate {
		body["allowDuplicate"] = true
	}
	if claim := c.claims.get(request.ProjectID, request.ProposalID); claim != "" {
		body["claim"] = claim
	}
	var answer promotionAnswer
	path := "/v1/proposals/" + url.PathEscape(request.ProposalID) + "/promotion"
	if err := c.do(ctx, http.MethodPost, path, nil, body, &answer); err != nil {
		return ports.ProposalPromotionOutcome{}, promotionError(err, request.ProposalID)
	}
	return ports.ProposalPromotionOutcome{
		Proposal:      answer.Proposal,
		RecordKind:    answer.Record.Kind,
		RecordID:      answer.Record.ID,
		Already:       answer.Already,
		RecordMissing: answer.RecordMissing,
	}, nil
}

// promotionError maps the refusals of the promotion route to the errors the
// local promotion returns.
func promotionError(err error, id string) error {
	var api *APIError
	routeMissing := errors.Is(err, domain.ErrNotFound) || (errors.As(err, &api) && api.StatusCode == http.StatusMethodNotAllowed)
	if routeMissing && ErrorCode(err) == "" {
		return fmt.Errorf("%w: %w", ports.ErrProposalPromotionUnsupported, err)
	}
	switch ErrorCode(err) {
	case proposalClaimedCode:
		return proposalClaimError(err, id)
	case promotionDuplicateCode:
		message := "an existing record holds the same text"
		var conflict *ConflictError
		if errors.As(err, &conflict) && conflict.Message != "" {
			message = conflict.Message
		}
		return fmt.Errorf("proposal %s: %s: %w", id, message, domain.ErrDuplicate)
	case promotionImportedElsewhereCode:
		return fmt.Errorf("%w: %w (proposal %s); dismiss it, or pass --allow-duplicate to promote it anyway",
			domain.ErrConflict, ports.ErrImportedElsewhere, id)
	}
	return err
}
