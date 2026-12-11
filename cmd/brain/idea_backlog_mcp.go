package main

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
)

// The local MCP backend serves the backlog actions (S9) by forwarding to the
// app; in server mode the app answers ErrUnsupported, which the MCP layer
// maps to the UNSUPPORTED refusal.
var _ mcpserver.IdeaBacklogBackend = mcpBackend{}

// MatchIdeas implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) MatchIdeas(ctx context.Context, opts app.IdeaMatchOptions) (app.IdeaMatchResult, error) {
	return b.app.MatchIdeas(ctx, opts)
}

// StartIdea implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) StartIdea(ctx context.Context, in app.IdeaStartInput) (app.IdeaStartResult, error) {
	return b.app.StartIdea(ctx, in)
}

// ReleaseIdea implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) ReleaseIdea(ctx context.Context, in app.IdeaReleaseInput) (domain.Idea, error) {
	return b.app.ReleaseIdea(ctx, in)
}

// CompleteIdea implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) CompleteIdea(ctx context.Context, in app.IdeaCompleteInput) (domain.Idea, error) {
	return b.app.CompleteIdea(ctx, in)
}

// DeferIdea implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) DeferIdea(ctx context.Context, in app.IdeaDeferInput) (app.IdeaDeferResult, error) {
	return b.app.DeferIdea(ctx, in)
}

// ConfirmIdeas implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) ConfirmIdeas(ctx context.Context, in app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error) {
	return b.app.ConfirmIdeas(ctx, in)
}

// AcceptIdeas implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) AcceptIdeas(ctx context.Context, in app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error) {
	return b.app.AcceptIdeas(ctx, in)
}

// IdeaPlan implements mcpserver.IdeaBacklogBackend.
// GuardIdeaClaim implements mcpserver.IdeaBacklogBackend.
func (b mcpBackend) GuardIdeaClaim(ctx context.Context, id string, actor app.IdeaActor, action string) error {
	return b.app.GuardIdeaClaim(ctx, id, actor, action)
}

func (b mcpBackend) IdeaPlan(ctx context.Context, opts app.IdeaPlanOptions) (app.IdeaPlan, error) {
	return b.app.IdeaPlan(ctx, opts)
}
