package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func (f *promoteFixture) ideas(t *testing.T) []domain.Idea {
	t.Helper()
	listed, err := f.app.ListIdeas(context.Background(), app.IdeaListOptions{ProjectID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	return listed.Ideas
}

func TestProposeIdeaCreatesProposalNotIdea(t *testing.T) {
	// Arrange
	f := newPromoteFixture(t, domain.PublishShared)
	secret := "ghp_" + "0123456789abcdefghijklmnopqrstuvwxyzAB"

	// Act
	result, err := f.app.ProposeIdea(context.Background(), app.IdeaProposalInput{
		ProjectID: "demo", Title: "  Dark theme  ", Due: "2026-12-03", Priority: "high",
		Body: "use token " + secret + " carefully",
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	proposal := result.Proposal
	if result.Already || proposal.Kind != domain.ProposalIdea || proposal.StatusOrPending() != domain.ProposalPending ||
		proposal.ProjectID != "demo" || proposal.Title != "Dark theme" ||
		proposal.ConnectionID != domain.IdeaProposalConnectionID {
		t.Fatalf("proposal = %+v", result)
	}
	stored, err := f.store.Get(context.Background(), "demo", proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string]string{}
	for _, section := range stored.Sections {
		sections[section.Heading] = section.Body
	}
	if sections["Title"] != "Dark theme" || sections["Due"] != "2026-12-03" || sections["Priority"] != "high" {
		t.Fatalf("sections = %+v", stored.Sections)
	}
	if strings.Contains(sections["Body"], secret) || !strings.Contains(sections["Body"], "[redacted]") {
		t.Fatalf("body was not redacted: %q", sections["Body"])
	}
	if ideas := f.ideas(t); len(ideas) != 0 {
		t.Fatalf("propose created ideas: %+v", ideas)
	}

	// A retry with the same content is the same proposal, not a duplicate.
	again, err := f.app.ProposeIdea(context.Background(), app.IdeaProposalInput{
		ProjectID: "demo", Title: "Dark theme", Due: "2026-12-03", Priority: "high",
		Body: "use token " + secret + " carefully",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !again.Already || again.Proposal.ID != proposal.ID || len(f.pending(t)) != 1 {
		t.Fatalf("retry = %+v, pending = %d", again, len(f.pending(t)))
	}
}

func TestProposeIdeaRefusesInvalidSections(t *testing.T) {
	f := newPromoteFixture(t, domain.PublishShared)
	cases := map[string]app.IdeaProposalInput{
		"missing title": {ProjectID: "demo", Title: "   "},
		"long title":    {ProjectID: "demo", Title: strings.Repeat("x", domain.MaxIdeaTitleChars+1)},
		"bad priority":  {ProjectID: "demo", Title: "x", Priority: "urgent"},
		"bad due":       {ProjectID: "demo", Title: "x", Due: "someday maybe"},
		"bad project":   {ProjectID: "nope", Title: "x"},
	}
	for name, input := range cases {
		if _, err := f.app.ProposeIdea(context.Background(), input); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	if pending := f.pending(t); len(pending) != 0 {
		t.Fatalf("a refused proposal was stored: %+v", pending)
	}
}

func TestAcceptIdeaProposalCreatesIdea(t *testing.T) {
	// Arrange
	f := newPromoteFixture(t, domain.PublishShared)
	ctx := context.Background()
	proposed, err := f.app.ProposeIdea(ctx, app.IdeaProposalInput{
		ProjectID: "demo", Title: "Dark theme", Due: "2026-12-03", Priority: "high", Body: "markdown body",
	})
	if err != nil {
		t.Fatal(err)
	}
	// An agent proposal has no source connection, and it never goes stale by
	// age alone: the owner can accept it weeks later without --force or --yes.
	f.clock = f.clock.Add(30 * 24 * time.Hour)

	// Act
	result, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if result.Record.Kind != domain.ProposalIdea || !strings.HasPrefix(result.Record.ID, "idea-") ||
		result.Proposal.StatusOrPending() != domain.ProposalPromoted || result.Proposal.PromotedRecordID != result.Record.ID {
		t.Fatalf("promote = %+v", result)
	}
	ideas := f.ideas(t)
	if len(ideas) != 1 {
		t.Fatalf("ideas = %+v", ideas)
	}
	idea := ideas[0]
	if idea.ID != result.Record.ID || idea.Title != "Dark theme" || idea.Body != "markdown body" ||
		idea.Priority != domain.IdeaPriorityHigh || idea.DueDate != "2026-12-03" || idea.DueAt != nil ||
		idea.Status != domain.IdeaOpen {
		t.Fatalf("idea = %+v", idea)
	}
	if idea.Source == nil || idea.Source.Type != domain.IdeaSourceProposal || idea.Source.ID != proposed.Proposal.ID {
		t.Fatalf("idea source = %+v", idea.Source)
	}

	// A rerun is idempotent and never writes a second idea.
	again, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if !again.Already || again.Record.ID != idea.ID || len(f.ideas(t)) != 1 {
		t.Fatalf("rerun = %+v", again)
	}
}

func TestAcceptIdeaProposalMapsTimedDueAndDefaults(t *testing.T) {
	f := newPromoteFixture(t, domain.PublishShared)
	ctx := context.Background()
	proposed, err := f.app.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: "demo", Title: "Call Bob", Due: "2026-12-04T09:30:00+03:00"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo"}); err != nil {
		t.Fatal(err)
	}
	ideas := f.ideas(t)
	if len(ideas) != 1 || ideas[0].DueAt == nil || ideas[0].DueDate != "" ||
		ideas[0].DueAt.Format(time.RFC3339) != "2026-12-04T09:30:00+03:00" ||
		ideas[0].Priority != domain.IdeaPriorityNormal || ideas[0].Body != "" {
		t.Fatalf("ideas = %+v", ideas)
	}
}

func TestProposeIdeaResolvesNaturalDueAtProposeTime(t *testing.T) {
	f := newPromoteFixture(t, domain.PublishShared)
	result, err := f.app.ProposeIdea(context.Background(), app.IdeaProposalInput{ProjectID: "demo", Title: "Ship", Due: "tomorrow"})
	if err != nil {
		t.Fatal(err)
	}
	want := f.clock.In(time.Local).AddDate(0, 0, 1).Format(domain.IdeaDateLayout)
	for _, section := range result.Proposal.Sections {
		if section.Heading == "Due" && section.Body == want {
			return
		}
	}
	t.Fatalf("sections = %+v, want Due %s", result.Proposal.Sections, want)
}

func TestRejectIdeaProposalCreatesNothing(t *testing.T) {
	// Arrange
	f := newPromoteFixture(t, domain.PublishShared)
	ctx := context.Background()
	input := app.IdeaProposalInput{ProjectID: "demo", Title: "Dark theme", Priority: "low"}
	proposed, err := f.app.ProposeIdea(ctx, input)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	result, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo", Dismiss: true})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !result.Dismissed || result.Proposal.StatusOrPending() != domain.ProposalDismissed {
		t.Fatalf("dismiss = %+v", result)
	}
	if ideas := f.ideas(t); len(ideas) != 0 {
		t.Fatalf("reject created ideas: %+v", ideas)
	}
	// Re-proposing the rejected content does not reopen it.
	again, err := f.app.ProposeIdea(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Already || again.Proposal.StatusOrPending() != domain.ProposalDismissed {
		t.Fatalf("re-propose = %+v", again)
	}
	// A dismissed idea proposal cannot be promoted afterwards.
	if _, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("promote after dismiss = %v, want conflict", err)
	}
	if ideas := f.ideas(t); len(ideas) != 0 {
		t.Fatalf("ideas = %+v", ideas)
	}
}

func TestIdeaProposalRefusesKindConversion(t *testing.T) {
	f := newPromoteFixture(t, domain.PublishShared)
	ctx := context.Background()
	proposed, err := f.app.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: "demo", Title: "Dark theme"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo", As: domain.ProposalNote}); err == nil {
		t.Fatal("an idea proposal was promoted as a note")
	}
	f.add(t, promoteClosedIssue("issue-closed", "Serialize writes"))
	f.digest(t)
	for _, proposal := range f.pending(t) {
		if proposal.Kind == domain.ProposalIdea {
			continue
		}
		if _, err := f.app.Promote(ctx, app.PromoteOptions{ProposalID: proposal.ID, ProjectID: "demo", As: domain.ProposalIdea}); err == nil {
			t.Fatalf("a %s proposal was promoted as an idea", proposal.Kind)
		}
	}
	if ideas := f.ideas(t); len(ideas) != 0 {
		t.Fatalf("ideas = %+v", ideas)
	}
}

func TestAddIdeaRefusesAForgedProposalSource(t *testing.T) {
	f := newPromoteFixture(t, domain.PublishShared)
	_, err := f.app.AddIdea(context.Background(), app.IdeaInput{
		ProjectID: "demo", Title: "Forged",
		Source: &domain.IdeaSource{Type: domain.IdeaSourceProposal, ID: "proposal-agent-0123456789ab"},
	})
	if err == nil {
		t.Fatal("a direct add with a proposal source was accepted")
	}
	if ideas := f.ideas(t); len(ideas) != 0 {
		t.Fatalf("ideas = %+v", ideas)
	}
}

func TestProposeIdeaRefusesProtectedTargets(t *testing.T) {
	ctx := context.Background()
	for name, limits := range map[string]config.LimitsConfig{
		"protected project":          {ProtectedProjects: []string{"demo"}},
		"protected glob":             {ProtectedGlobs: []string{"projects/demo/ideas/**"}},
		"protected canonical id":     {ProtectedProjects: []string{"demo"}},
		"protected glob by alias id": {ProtectedGlobs: []string{"projects/demo/**"}},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			dataDir := t.TempDir()
			store, err := fsstore.New(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.PutProject(ctx, domain.Project{ID: "demo", Name: "Demo", Aliases: []string{"dm"}}); err != nil {
				t.Fatal(err)
			}
			cfg := config.Default()
			cfg.Mode = config.ModeLocal
			cfg.DataDir = dataDir
			cfg.Limits = limits
			guarded := app.New(cfg, app.Dependencies{Store: store, Proposals: store})
			selector := "demo"
			if strings.Contains(name, "canonical") || strings.Contains(name, "alias") {
				selector = "dm"
			}

			// Act
			_, err = guarded.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: selector, Title: "Dark theme"})

			// Assert
			protectedError(t, err)
			proposals, listErr := store.List(ctx, "demo", ports.ProposalListOptions{})
			if listErr != nil || len(proposals) != 0 {
				t.Fatalf("a protected proposal was stored: %+v, %v", proposals, listErr)
			}
		})
	}
}

// An idea proposal is refused at propose time when its title or body is over
// the idea limits (the domain 200 code points, and a lowered configured
// limits.max_title_chars or max_body_bytes), not later when the owner accepts
// it, and nothing is queued.
func TestProposeIdeaEnforcesIdeaLimits(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newPromoteFixture(t, domain.PublishShared)
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	cfg.Limits = config.LimitsConfig{MaxBodyBytes: 10, MaxTitleChars: 12}
	limited := app.New(cfg, app.Dependencies{Store: f.store, Proposals: f.store, Now: func() time.Time { return f.clock }})
	cases := map[string]app.IdeaProposalInput{
		"body over max_body_bytes":   {ProjectID: "demo", Title: "Short", Body: "eleven byte"},
		"title over max_title_chars": {ProjectID: "demo", Title: "Thirteen char"},
		"title over 200 code points": {ProjectID: "demo", Title: strings.Repeat("ж", 201)},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			_, err := limited.ProposeIdea(ctx, input)

			// Assert
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("ProposeIdea = %v, want a limit or validation error", err)
			}
		})
	}
	pending, err := f.store.List(ctx, "demo", ports.ProposalListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("an oversized proposal was queued: %+v", pending)
	}
}

// crashingStatusStore commits the record and then fails the first status
// update, like a crash between the idea write and the proposal update.
type crashingStatusStore struct {
	*fsstore.Store
	crashed bool
}

func (s *crashingStatusStore) SetStatus(ctx context.Context, projectID, id string, status domain.ProposalStatus, recordID string) (domain.Proposal, error) {
	if !s.crashed {
		s.crashed = true
		return domain.Proposal{}, errors.New("simulated crash before the status update")
	}
	return s.Store.SetStatus(ctx, projectID, id, status, recordID)
}

// A crash after the idea write, then a trash of that idea, then a re-accept
// must not create a second idea: the scan for the promoted idea also looks at
// trashed ideas.
func TestAcceptIdeaProposalAfterCrashAndTrashCreatesNoSecondIdea(t *testing.T) {
	// Arrange
	ctx := context.Background()
	f := newPromoteFixture(t, domain.PublishShared)
	crashing := &crashingStatusStore{Store: f.store}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	a := app.New(cfg, app.Dependencies{Store: f.store, Proposals: crashing, Now: func() time.Time { return f.clock }})
	proposed, err := a.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: "demo", Title: "Crash safe"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo"}); err == nil {
		t.Fatalf("the simulated crash did not fail the first accept")
	}
	written := f.ideas(t)
	if len(written) != 1 {
		t.Fatalf("ideas after the crash = %+v, want the one written idea", written)
	}
	if _, err := a.TrashIdea(ctx, "", written[0].ID); err != nil {
		t.Fatalf("TrashIdea: %v", err)
	}

	// Act
	result, err := a.Promote(ctx, app.PromoteOptions{ProposalID: proposed.Proposal.ID, ProjectID: "demo"})

	// Assert
	if err != nil {
		t.Fatalf("re-accept: %v", err)
	}
	if result.Record.ID != written[0].ID {
		t.Fatalf("re-accept record = %+v, want the trashed idea %s", result.Record, written[0].ID)
	}
	if live := f.ideas(t); len(live) != 0 {
		t.Fatalf("re-accept created a second idea: %+v", live)
	}
}
