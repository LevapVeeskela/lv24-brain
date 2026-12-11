package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// mcpNoSession is an MCP call without session_id: an agent all the same.
var mcpNoSession = app.IdeaActor{AgentSurface: true}

// Review item 5: an MCP call without a session is an agent. It cannot start,
// release or confirm; its done records an unconfirmed agent completion and is
// refused on another holder's live claim.
func TestIdeaAgentWithoutSession(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	free := f.add(t, app.IdeaInput{Title: "Free work"})
	held := f.add(t, app.IdeaInput{Title: "Held work"})
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: free.ID, Actor: mcpNoSession}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("start without a session = %v", err)
	}
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: held.ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: held.ID, Actor: mcpNoSession}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("release without a session = %v", err)
	}
	_, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: held.ID, Actor: mcpNoSession})
	if !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "start it first: brain_idea action=start, or ask the owner") {
		t.Fatalf("done without a session on a live claim = %v", err)
	}
	done, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: free.ID, Actor: mcpNoSession})
	if err != nil || done.Completion == nil || done.Completion.By != domain.IdeaCompletedByAgent || done.Completion.Confirmed {
		t.Fatalf("done without a session = %+v, %v", done.Completion, err)
	}
	if _, err := f.app.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{free.ID}, Actor: mcpNoSession}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("confirm without a session = %v", err)
	}
	_, err = f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: held.ID, Actor: sessionTwo})
	if !errors.Is(err, domain.ErrForbidden) || !strings.Contains(err.Error(), "start it first: brain_idea action=start, or ask the owner") {
		t.Fatalf("done by another session = %v", err)
	}
}

// Review item 6: an agent cannot strip another holder's live claim sideways;
// the holder and the owner can.
func TestIdeaClaimGuardAgainstSidewaysEdits(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Held work"})
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	open := domain.IdeaOpen
	_, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Status: &open, Actor: sessionTwo})
	if !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "sess-one") {
		t.Fatalf("update status=open by another session = %v", err)
	}
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionTwo}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("start after the refused update = %v", err)
	}
	if got := f.get(t, idea.ID); got.Claim == nil || got.Claim.Session != "sess-one" {
		t.Fatalf("the claim moved: %+v", got.Claim)
	}
	if _, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, ProjectID: "p2", Actor: mcpNoSession}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("move by an MCP call = %v", err)
	}
	for _, action := range []string{"drop", "reopen", "rm", "snooze"} {
		for _, actor := range []app.IdeaActor{sessionTwo, mcpNoSession} {
			if err := f.app.GuardIdeaClaim(ctx, idea.ID, actor, action); !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "sess-one") {
				t.Fatalf("guard %s for %+v = %v", action, actor, err)
			}
		}
		if err := f.app.GuardIdeaClaim(ctx, idea.ID, sessionOne, action); err != nil {
			t.Fatalf("the holder's %s = %v", action, err)
		}
		if err := f.app.GuardIdeaClaim(ctx, idea.ID, owner, action); err != nil {
			t.Fatalf("the owner's %s = %v", action, err)
		}
	}
	title := "Renamed held work"
	if _, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Title: &title, Actor: sessionTwo}); err != nil {
		t.Fatalf("a title edit leaves the claim alone and is allowed: %v", err)
	}
	f.clock = f.clock.Add(domain.IdeaClaimStaleAfter + 1)
	if err := f.app.GuardIdeaClaim(ctx, idea.ID, sessionTwo, "drop"); err != nil {
		t.Fatalf("a stale claim does not guard: %v", err)
	}
	f.clock = f.clock.Add(-domain.IdeaClaimStaleAfter - 1)
	updated, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Status: &open})
	if err != nil || updated.Idea.Status != domain.IdeaOpen || updated.Idea.Claim != nil {
		t.Fatalf("the owner's update = %+v, %v", updated.Idea, err)
	}
}

// Review item 8: the owner releases any claim; an agent may not start what it
// deferred itself; another session may, and the item stays unreviewed.
func TestIdeaOwnerReleaseAndDeferredStart(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Held work", Status: domain.IdeaSomeday})
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	released, err := f.app.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: idea.ID, Actor: owner})
	if err != nil || released.Claim != nil || released.Status != domain.IdeaSomeday {
		t.Fatalf("owner release = %+v, %v", released, err)
	}

	deferred, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "Split the doctor checks", Why: "noticed", Actor: sessionOne})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.app.StartIdea(ctx, app.IdeaStartInput{ID: deferred.Idea.ID, Actor: sessionOne})
	if !errors.Is(err, domain.ErrForbidden) || !strings.Contains(err.Error(), "do it within the task or leave it deferred") {
		t.Fatalf("start of the session's own deferred idea = %v", err)
	}
	started, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: deferred.Idea.ID, Actor: sessionTwo})
	if err != nil || !started.Idea.AwaitingAcceptance() {
		t.Fatalf("another session's start = %+v, %v", started.Idea, err)
	}
	review, err := f.app.ReviewIdeas(ctx, app.IdeaReviewOptions{ProjectID: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range review.FromAgents {
		found = found || item.ID == deferred.Idea.ID
	}
	if !found {
		t.Fatalf("a started unreviewed deferred idea left \"from agents\": %+v", review.FromAgents)
	}
}

// Review item 9: accept also marks reviewed an agent idea whose deferred block
// an older engine dropped.
func TestIdeaAcceptCoversLostDeferredBlock(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	deferred, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "Split the doctor checks", Why: "noticed", Actor: sessionOne})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MutateIdea(ctx, deferred.Idea.ID, deferred.Idea.UpdatedAt, func(idea *domain.Idea) error {
		idea.Deferred = nil // what a 0.32 rewrite leaves
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.AcceptIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{deferred.Idea.ID}})
	if err != nil || len(result.Changed) != 1 {
		t.Fatalf("accept of a lost-block idea = %+v, %v", result, err)
	}
	if got := f.get(t, deferred.Idea.ID); !got.Provenance.Reviewed {
		t.Fatalf("not reviewed: %+v", got.Provenance)
	}
	ownerIdea := f.add(t, app.IdeaInput{Title: "The owner's own"})
	result, err = f.app.AcceptIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{ownerIdea.ID}})
	if err != nil || len(result.Skipped) != 1 {
		t.Fatalf("accept of an owner idea = %+v, %v", result, err)
	}
}

// Review item 10: trashed deferred ideas still count against the cap, and
// seen stops at 99.
func TestIdeaDeferCapCountsTrashAndSeenStops(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	titles := []string{"Split the doctor checks", "Document the merge driver", "Trim the hook budget", "Rename the outbox table", "Cache the registry lookups"}
	var first domain.Idea
	for i, title := range titles {
		result, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: title, Why: "later", Actor: sessionOne})
		if err != nil {
			t.Fatalf("defer %d: %v", i, err)
		}
		if i == 0 {
			first = result.Idea
		}
	}
	if _, err := f.app.TrashIdea(ctx, "", first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p2", Title: "Sixth item after a trash", Why: "later", Actor: sessionOne}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("trash reset the cap: %v", err)
	}

	list, err := f.app.ListIdeas(ctx, app.IdeaListOptions{ProjectID: "p1", Statuses: []domain.IdeaStatus{domain.IdeaSomeday}})
	if err != nil || len(list.Ideas) == 0 {
		t.Fatal(err)
	}
	target := list.Ideas[0]
	if _, err := f.store.MutateIdea(ctx, target.ID, target.UpdatedAt, func(idea *domain.Idea) error {
		deferred := *idea.Deferred
		deferred.Seen = 99
		idea.Deferred = &deferred
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: target.Title, Why: "again", Actor: sessionTwo})
	if err != nil || !again.Duplicate || again.Idea.Deferred.Seen != 99 {
		t.Fatalf("seen past 99 = %+v, %v", again.Idea.Deferred, err)
	}
}

// Review item 11: a long non-ASCII machine name is cut on a rune boundary.
func TestIdeaStartCutsMachineOnRuneBoundary(t *testing.T) {
	long := strings.Repeat("ж", 40) // 80 bytes
	f := newBacklogFixture(t, func(cfg *config.BrainConfig) { cfg.MachineID = long })
	idea := f.add(t, app.IdeaInput{Title: "Held work"})
	started, err := f.app.StartIdea(context.Background(), app.IdeaStartInput{ID: idea.ID, Actor: sessionOne})
	if err != nil {
		t.Fatalf("StartIdea with a long machine name: %v", err)
	}
	machine := started.Idea.Claim.Machine
	if !utf8.ValidString(machine) || machine == "" || len(machine) > domain.MaxAttributionHarnessBytes || !strings.HasPrefix(long, machine) {
		t.Fatalf("machine = %q (%d bytes)", machine, len(machine))
	}
}

// Review item 13: match never repairs a dirty index: it answers from the
// projection as it is, says the index is stale and leaves the marker alone.
func TestIdeaMatchLeavesDirtyIndexAlone(t *testing.T) {
	dataDir := ""
	f := newBacklogFixture(t, func(cfg *config.BrainConfig) { dataDir = cfg.DataDir })
	f.add(t, app.IdeaInput{Title: "Rework the export filter"})
	marker := filepath.Join(dataDir, "index", "dirty")
	if err := os.WriteFile(marker, []byte("2026-12-10T09:00:00Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := f.app.MatchIdeas(context.Background(), app.IdeaMatchOptions{ProjectID: "p1", Text: "export filter"})
	if err != nil || len(result.Matches) == 0 || !strings.Contains(result.Note, "index is stale") {
		t.Fatalf("match on a dirty index = %+v, %v", result, err)
	}
	if raw, err := os.ReadFile(marker); err != nil || string(raw) != "2026-12-10T09:00:00Z\n" {
		t.Fatalf("match touched the dirty marker: %q, %v", raw, err)
	}
}

// Review item 13: match never sends the task text to the embedder, even with
// hybrid search configured (the same configuration does for brain search).
func TestIdeaMatchNeverEmbeds(t *testing.T) {
	f := newHybridFixture(t, true)
	f.cfg.Search.Hybrid = config.SearchHybridOn
	application := f.app()
	ctx := context.Background()
	if _, err := application.AddIdea(ctx, app.IdeaInput{ProjectID: "demo", Title: "Rollout canary checklist"}); err != nil {
		t.Fatal(err)
	}
	before := f.embedder.queries
	result, err := application.MatchIdeas(ctx, app.IdeaMatchOptions{ProjectID: "demo", Text: "rollout canary"})
	if err != nil {
		t.Fatal(err)
	}
	if f.embedder.queries != before {
		t.Fatalf("match embedded the task text (%d query embeddings)", f.embedder.queries-before)
	}
	if len(result.Matches) == 0 {
		t.Fatalf("lexical match found nothing: %+v", result)
	}
	if _, err := application.SearchWithReport(ctx, app.SearchOptions{Text: "rollout canary", ProjectID: "demo", Hybrid: app.SearchHybridConfig}); err != nil {
		t.Fatal(err)
	}
	if f.embedder.queries == before {
		t.Fatal("control: a configured hybrid search did not embed, so the match check proves nothing")
	}
}

// Re-review item 1: an agent cannot set doing or done by a status edit, which
// would skip the claim or record the owner's confirmed completion.
func TestIdeaAgentStatusEditRefused(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Plain work"})
	for _, status := range []domain.IdeaStatus{domain.IdeaDoing, domain.IdeaDone} {
		for _, actor := range []app.IdeaActor{sessionOne, mcpNoSession} {
			next := status
			_, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Status: &next, Actor: actor})
			if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "not a status edit") {
				t.Fatalf("agent %+v status edit to %s = %v", actor, status, err)
			}
		}
	}
	if got := f.get(t, idea.ID); got.Status != domain.IdeaOpen || got.Completion != nil || got.Claim != nil {
		t.Fatalf("a refused edit changed the idea: %+v", got)
	}
	done := domain.IdeaDone
	updated, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Status: &done})
	if err != nil || updated.Idea.Completion == nil || updated.Idea.Completion.By != domain.IdeaCompletedByOwner {
		t.Fatalf("owner done by edit = %+v, %v", updated.Idea.Completion, err)
	}
}
