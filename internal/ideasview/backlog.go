package ideasview

import (
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Plan is the JSON shape of `brain plan --json` (its data), brain_idea
// action=plan and GET /v1/ideas/plan: one project's backlog view. Every
// list is an array; inbox_idea_proposals is null for a store without a
// proposal queue.
type Plan struct {
	ProjectID          string   `json:"project_id"`
	ProjectSource      string   `json:"project_source"`
	InWork             []Row    `json:"in_work"`
	Next               []Row    `json:"next"`
	NextCount          int      `json:"next_count"`
	Later              int      `json:"later"`
	FromAgents         []Row    `json:"from_agents"`
	Unconfirmed        []Row    `json:"unconfirmed"`
	InboxIdeaProposals *int     `json:"inbox_idea_proposals"`
	NextAction         string   `json:"next_action"`
	Active             []string `json:"active"`
	Stuck              []Row    `json:"stuck"`
}

// PlanOf maps the app's plan to its JSON shape.
func PlanOf(plan app.IdeaPlan) Plan {
	var inbox *int
	if plan.InboxIdeaProposals >= 0 {
		count := plan.InboxIdeaProposals
		inbox = &count
	}
	active := plan.Active
	if active == nil {
		active = []string{}
	}
	return Plan{
		ProjectID: plan.ProjectID, ProjectSource: plan.ProjectSource,
		InWork: Rows(plan.InWork, false), Next: Rows(plan.Next, false),
		NextCount: plan.NextCount, Later: plan.Later,
		FromAgents: Rows(plan.FromAgents, false), Unconfirmed: Rows(plan.Unconfirmed, false),
		InboxIdeaProposals: inbox, NextAction: plan.NextAction, Active: active,
		Stuck: Rows(plan.Stuck, false),
	}
}

// BatchSkip is one id confirm or accept left unchanged, with the reason.
type BatchSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// OwnerBatch is the answer of confirm and accept on the CLI, MCP and the
// local API bulk routes.
type OwnerBatch struct {
	Changed []Row       `json:"changed"`
	Skipped []BatchSkip `json:"skipped"`
}

// OwnerBatchOf maps a batch result to its JSON shape.
func OwnerBatchOf(result app.IdeaOwnerBatchResult) OwnerBatch {
	skipped := make([]BatchSkip, 0, len(result.Skipped))
	for _, skip := range result.Skipped {
		skipped = append(skipped, BatchSkip{ID: skip.ID, Reason: skip.Reason})
	}
	return OwnerBatch{Changed: Rows(result.Changed, false), Skipped: skipped}
}

// ClaimOf renders one claim as the row's claim object; nil for none.
func ClaimOf(claim *domain.IdeaClaim) *Claim { return claimOf(claim) }
