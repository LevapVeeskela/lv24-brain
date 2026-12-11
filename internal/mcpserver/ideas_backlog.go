package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

// IdeaBacklogBackend is implemented by backends that serve the backlog
// actions of S9 (match, start, release, done with a commit, defer, confirm,
// accept, plan). It is optional: a backend without it (server mode) refuses
// those actions as unsupported. The signatures are the app's, so the local
// backend forwards without mapping.
type IdeaBacklogBackend interface {
	MatchIdeas(ctx context.Context, opts app.IdeaMatchOptions) (app.IdeaMatchResult, error)
	StartIdea(ctx context.Context, in app.IdeaStartInput) (app.IdeaStartResult, error)
	ReleaseIdea(ctx context.Context, in app.IdeaReleaseInput) (domain.Idea, error)
	CompleteIdea(ctx context.Context, in app.IdeaCompleteInput) (domain.Idea, error)
	DeferIdea(ctx context.Context, in app.IdeaDeferInput) (app.IdeaDeferResult, error)
	ConfirmIdeas(ctx context.Context, in app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error)
	AcceptIdeas(ctx context.Context, in app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error)
	IdeaPlan(ctx context.Context, opts app.IdeaPlanOptions) (app.IdeaPlan, error)
	// GuardIdeaClaim refuses an agent edit that would strip another
	// holder's live claim (status or project update, drop, reopen, rm,
	// snooze).
	GuardIdeaClaim(ctx context.Context, id string, actor app.IdeaActor, action string) error
}

// ideaBacklogArgs names the actions each backlog argument belongs to.
var ideaBacklogArgs = map[string][]string{
	"commit":    {"done"},
	"take_over": {"start"},
	"why":       {"defer"},
	"ids":       {"confirm", "accept"},
}

// checkIdeaBacklogArgs refuses a backlog argument sent to an action that does
// not take it, and the owner actions: every MCP call is an agent, with or
// without session_id.
func checkIdeaBacklogArgs(action string, args ideaArgs) error {
	present := map[string]bool{
		"commit": args.Commit != nil, "take_over": args.TakeOver, "why": args.Why != nil, "ids": args.IDs != nil,
	}
	for name, actions := range ideaBacklogArgs {
		if present[name] && !containsString(actions, action) {
			return refusalInvalidf("%s is only for %s", name, strings.Join(actions, " and "))
		}
	}
	if action == "confirm" || action == "accept" {
		return &RefusalError{Refusal: Refusal{
			Code:       RefusalUnsupported,
			Message:    action + " is an owner action and is refused over MCP (every MCP call is an agent, with or without session_id)",
			TryInstead: "leave it to the owner: brain idea " + action + " in a shell, or brain plan",
		}}
	}
	return nil
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// backlogBackend returns the optional backlog backend or the documented
// unsupported refusal.
func backlogBackend(backend IdeaBackend, action string) (IdeaBacklogBackend, error) {
	backlog, ok := backend.(IdeaBacklogBackend)
	if !ok {
		return nil, unsupportedBackend("brain_idea(action="+action+")", "brain idea "+action+" in a shell on a local brain")
	}
	return backlog, nil
}

// ideaActor is the caller of a backlog action. Every MCP call is an agent;
// session_id names its session when sent.
func ideaActor(args ideaArgs) app.IdeaActor {
	return app.IdeaActor{
		AgentSurface: true,
		Session:      strings.TrimSpace(optionalString(args.SessionID)),
		Harness:      strings.TrimSpace(optionalString(args.Harness)),
	}
}

// ideaDone completes an idea. A backend with the backlog actions records
// how (agent or owner, commit); an agent session may complete only an idea
// it started. A backend without them keeps the 0.32 status update.
func (s *Server) ideaDone(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	backlog, ok := backend.(IdeaBacklogBackend)
	if !ok {
		if args.Commit != nil {
			return toolResult{}, unsupportedBackend("brain_idea(action=done, commit)", "done without commit")
		}
		return s.ideaSetStatus(ctx, backend, args, string(domain.IdeaDone), false)
	}
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	if _, err := s.checkIdeaLiveWrite(ctx, backend, id); err != nil {
		return toolResult{}, err
	}
	idea, err := backlog.CompleteIdea(ctx, app.IdeaCompleteInput{
		ID: id, Note: optionalString(args.Note), Commit: optionalString(args.Commit), Actor: ideaActor(args),
	})
	if err != nil {
		return toolResult{}, ideaBacklogError(err)
	}
	return ideaWriteResult(IdeaWrite{Idea: idea}), nil
}

// ideaMatch ranks the project's open, doing and someday ideas against the
// task text (query). An unusable index answers an empty list with a note.
func (s *Server) ideaMatch(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	backlog, err := backlogBackend(backend, "match")
	if err != nil {
		return toolResult{}, err
	}
	text, err := requireText("query", optionalString(args.Query))
	if err != nil {
		return toolResult{}, err
	}
	if args.Limit < 0 || args.Limit > app.MaxIdeaMatchLimit {
		return toolResult{}, refusalInvalidf("limit must be between 1 and %d", app.MaxIdeaMatchLimit)
	}
	projectID, err := s.optionalProject(ctx, optionalString(args.Project))
	if err != nil {
		return toolResult{}, err
	}
	result, err := backlog.MatchIdeas(ctx, app.IdeaMatchOptions{ProjectID: projectID, Text: text, Limit: args.Limit})
	if err != nil {
		return toolResult{}, ideaBacklogError(err)
	}
	if err := s.policy.checkProject(result.ProjectID); err != nil {
		return toolResult{}, err
	}
	out := IdeaMatchView(result)
	return toolResult{Text: ideaMatchText(result), Structured: out}, nil
}

// IdeaMatchRow is one ranked idea of match.
type IdeaMatchRow struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Status      string  `json:"status"`
	Score       float64 `json:"score"`
	ClaimHolder string  `json:"claim_holder,omitempty"`
	Deferred    bool    `json:"deferred"`
	Unreviewed  bool    `json:"unreviewed"`
}

// IdeaMatchOutput is the match answer shared by the CLI and MCP.
type IdeaMatchOutput struct {
	ProjectID string         `json:"project_id"`
	Matches   []IdeaMatchRow `json:"matches"`
	Note      string         `json:"note,omitempty"`
}

// IdeaMatchView maps a match result to its JSON shape.
func IdeaMatchView(result app.IdeaMatchResult) IdeaMatchOutput {
	rows := make([]IdeaMatchRow, 0, len(result.Matches))
	for _, match := range result.Matches {
		row := IdeaMatchRow{
			ID: match.Idea.ID, Title: match.Idea.Title, Status: string(match.Idea.Status), Score: match.Score,
			Deferred: match.Idea.Deferred != nil, Unreviewed: match.Idea.Provenance.NeedsReview(),
		}
		if claim := match.Idea.LiveClaim(); claim != nil {
			row.ClaimHolder = claim.Holder()
		}
		rows = append(rows, row)
	}
	return IdeaMatchOutput{ProjectID: result.ProjectID, Matches: rows, Note: result.Note}
}

// ideaMatchText is one line per match: status, title, id and flags.
func ideaMatchText(result app.IdeaMatchResult) string {
	if len(result.Matches) == 0 {
		if result.Note != "" {
			return "no matching backlog item (" + result.Note + ")"
		}
		return "no matching backlog item"
	}
	lines := make([]string, 0, len(result.Matches))
	for _, match := range result.Matches {
		line := fmt.Sprintf("%s %s · %s", match.Idea.Status, match.Idea.Title, match.Idea.ID)
		if claim := match.Idea.LiveClaim(); claim != nil {
			line += " · claimed by " + claim.Holder()
		}
		if match.Idea.Deferred != nil {
			line += " · deferred"
		}
		if match.Idea.Provenance.NeedsReview() {
			line += " · unreviewed"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// ideaStart claims an idea for the caller.
func (s *Server) ideaStart(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	backlog, err := backlogBackend(backend, "start")
	if err != nil {
		return toolResult{}, err
	}
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	if _, err := s.checkIdeaLiveWrite(ctx, backend, id); err != nil {
		return toolResult{}, err
	}
	if err := requireSessionID(args, "start"); err != nil {
		return toolResult{}, err
	}
	result, err := backlog.StartIdea(ctx, app.IdeaStartInput{ID: id, Actor: ideaActor(args), TakeOver: args.TakeOver})
	if err != nil {
		return toolResult{}, ideaBacklogError(err)
	}
	out := ideaStartOutput{Idea: ideasview.RowOf(result.Idea, true), ProjectSource: app.IdeaProjectExplicit}
	text := ideaText(result.Idea, false)
	if result.Previous != nil {
		out.PreviousClaim = &ideasview.Claim{
			Session: result.Previous.Session, Harness: result.Previous.Harness, Machine: result.Previous.Machine,
			At: ideasview.Time(result.Previous.At), Holder: result.Previous.Holder(),
		}
		text += "\ntook over the claim of " + result.Previous.Holder()
	}
	return toolResult{Text: text, Structured: out}, nil
}

// ideaStartOutput is a started idea plus the claim it took over.
type ideaStartOutput struct {
	Idea          ideasview.Row    `json:"idea"`
	ProjectSource string           `json:"project_source"`
	PreviousClaim *ideasview.Claim `json:"previous_claim"`
}

// ideaRelease gives a claim up.
func (s *Server) ideaRelease(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	backlog, err := backlogBackend(backend, "release")
	if err != nil {
		return toolResult{}, err
	}
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	if _, err := s.checkIdeaLiveWrite(ctx, backend, id); err != nil {
		return toolResult{}, err
	}
	if err := requireSessionID(args, "release"); err != nil {
		return toolResult{}, err
	}
	idea, err := backlog.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: id, Actor: ideaActor(args)})
	if err != nil {
		return toolResult{}, ideaBacklogError(err)
	}
	return ideaWriteResult(IdeaWrite{Idea: idea}), nil
}

// ideaDefer records deferred work for the calling session.
func (s *Server) ideaDefer(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	backlog, err := backlogBackend(backend, "defer")
	if err != nil {
		return toolResult{}, err
	}
	if err := requireSessionID(args, "defer"); err != nil {
		return toolResult{}, err
	}
	title := optionalString(args.Title)
	if title == "" {
		return toolResult{}, refusalInvalid("title is required")
	}
	if args.Status != nil || args.Source != nil || len(args.Clear) > 0 || args.RemindBeforeMinutes != nil || args.ID != "" {
		return toolResult{}, refusalInvalid("defer takes title, why, body, project, priority, due_at or due_date, tags (plus session_id and harness)")
	}
	if err := checkIdeaPriority(args.Priority); err != nil {
		return toolResult{}, err
	}
	dueAt, dueDate, err := ideaDue(args.DueAt, args.DueDate)
	if err != nil {
		return toolResult{}, err
	}
	projectID, err := s.ideaAddProject(ctx, optionalString(args.Project))
	if err != nil {
		return toolResult{}, err
	}
	result, err := backlog.DeferIdea(ctx, app.IdeaDeferInput{
		ProjectID: projectID, Title: title, Why: optionalString(args.Why), Body: optionalRaw(args.Body),
		DueAt: dueAt, DueDate: dueDate, Priority: domain.IdeaPriority(strings.ToLower(optionalString(args.Priority))),
		Tags: args.Tags, Actor: ideaActor(args),
	})
	if err != nil {
		return toolResult{}, ideaBacklogError(err)
	}
	text := ideaText(result.Idea, false)
	if result.Duplicate {
		text = "already in the backlog as " + result.Idea.ID + "; no new idea written\n" + text
	}
	return toolResult{Text: text, Structured: ideaDeferOutput{
		Idea: ideasview.RowOf(result.Idea, true), ProjectSource: result.ProjectSource, Duplicate: result.Duplicate,
	}}, nil
}

// ideaDeferOutput is the deferred idea; Duplicate names an existing one.
type ideaDeferOutput struct {
	Idea          ideasview.Row `json:"idea"`
	ProjectSource string        `json:"project_source"`
	Duplicate     bool          `json:"duplicate"`
}

// ideaConfirm and ideaAccept are owner actions: checkIdeaBacklogArgs already
// refused them with a session id.
func (s *Server) ideaConfirm(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	return s.ideaOwnerBatch(ctx, backend, args, "confirm")
}

func (s *Server) ideaAccept(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	return s.ideaOwnerBatch(ctx, backend, args, "accept")
}

func (s *Server) ideaOwnerBatch(ctx context.Context, backend IdeaBackend, args ideaArgs, action string) (toolResult, error) {
	backlog, err := backlogBackend(backend, action)
	if err != nil {
		return toolResult{}, err
	}
	input := app.IdeaOwnerBatchInput{IDs: args.IDs, All: args.All, Actor: ideaActor(args)}
	if args.All {
		input.ProjectID, err = s.writeProject(ctx, optionalString(args.Project))
		if err != nil {
			return toolResult{}, err
		}
	} else {
		for _, id := range args.IDs {
			if _, err := s.checkIdeaLiveWrite(ctx, backend, strings.TrimSpace(id)); err != nil {
				return toolResult{}, err
			}
		}
	}
	run := backlog.ConfirmIdeas
	if action == "accept" {
		run = backlog.AcceptIdeas
	}
	result, err := run(ctx, input)
	if err != nil {
		return toolResult{}, ideaBacklogError(err)
	}
	out := IdeaOwnerBatchView(result)
	return toolResult{
		Text:       fmt.Sprintf("%s: %d changed, %d skipped", action, len(out.Changed), len(out.Skipped)),
		Structured: out,
	}, nil
}

// writeProject resolves the project of a batch write under the write policy.
func (s *Server) writeProject(ctx context.Context, selector string) (string, error) {
	if strings.TrimSpace(selector) == "" {
		return "", refusalInvalid("all=true needs project")
	}
	target, err := s.writeTarget(ctx, selector)
	if err != nil {
		return "", err
	}
	return target.ID, nil
}

// IdeaBatchSkip is one id confirm or accept left unchanged.
type IdeaBatchSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// IdeaOwnerBatchOutput is the confirm and accept answer of the CLI and MCP.
type IdeaOwnerBatchOutput struct {
	Changed []ideasview.Row `json:"changed"`
	Skipped []IdeaBatchSkip `json:"skipped"`
}

// IdeaOwnerBatchView maps a batch result to its JSON shape.
func IdeaOwnerBatchView(result app.IdeaOwnerBatchResult) IdeaOwnerBatchOutput {
	skipped := make([]IdeaBatchSkip, 0, len(result.Skipped))
	for _, skip := range result.Skipped {
		skipped = append(skipped, IdeaBatchSkip{ID: skip.ID, Reason: skip.Reason})
	}
	return IdeaOwnerBatchOutput{Changed: ideasview.Rows(result.Changed, false), Skipped: skipped}
}

// ideaPlan is the read-only backlog view of one project.
func (s *Server) ideaPlan(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	backlog, err := backlogBackend(backend, "plan")
	if err != nil {
		return toolResult{}, err
	}
	projectID, err := s.optionalProject(ctx, optionalString(args.Project))
	if err != nil {
		return toolResult{}, err
	}
	plan, err := backlog.IdeaPlan(ctx, app.IdeaPlanOptions{ProjectID: projectID})
	if err != nil {
		return toolResult{}, ideaBacklogError(err)
	}
	if err := s.policy.checkProject(plan.ProjectID); err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Text:       app.RenderIdeaPlan(plan, time.Now()),
		Structured: map[string]any{"plan": IdeaPlanView(plan)},
	}, nil
}

// IdeaPlanOutput is the JSON shape of `brain plan --json` and
// brain_idea(action=plan).
type IdeaPlanOutput struct {
	ProjectID          string          `json:"project_id"`
	ProjectSource      string          `json:"project_source"`
	InWork             []ideasview.Row `json:"in_work"`
	Next               []ideasview.Row `json:"next"`
	NextCount          int             `json:"next_count"`
	Later              int             `json:"later"`
	FromAgents         []ideasview.Row `json:"from_agents"`
	Unconfirmed        []ideasview.Row `json:"unconfirmed"`
	InboxIdeaProposals *int            `json:"inbox_idea_proposals"`
	NextAction         string          `json:"next_action"`
	Active             []string        `json:"active"`
	Stuck              []ideasview.Row `json:"stuck"`
}

// IdeaPlanView maps a plan to its JSON shape. A store without a proposal
// queue reports inbox_idea_proposals as null.
func IdeaPlanView(plan app.IdeaPlan) IdeaPlanOutput {
	var inbox *int
	if plan.InboxIdeaProposals >= 0 {
		count := plan.InboxIdeaProposals
		inbox = &count
	}
	active := plan.Active
	if active == nil {
		active = []string{}
	}
	return IdeaPlanOutput{
		ProjectID: plan.ProjectID, ProjectSource: plan.ProjectSource,
		InWork: ideasview.Rows(plan.InWork, false), Next: ideasview.Rows(plan.Next, false),
		NextCount: plan.NextCount, Later: plan.Later,
		FromAgents: ideasview.Rows(plan.FromAgents, false), Unconfirmed: ideasview.Rows(plan.Unconfirmed, false),
		InboxIdeaProposals: inbox, NextAction: plan.NextAction, Active: active,
		Stuck: ideasview.Rows(plan.Stuck, false),
	}
}

// ideaBacklogError maps a claim conflict to a refusal that names the holder,
// and the owner-action and agent-done refusals to UNSUPPORTED with a hint.
func ideaBacklogError(err error) error {
	var conflict *app.IdeaClaimConflictError
	if errors.As(err, &conflict) {
		return &RefusalError{Refusal: Refusal{
			Code:       RefusalConflict,
			Message:    err.Error(),
			TryInstead: "brain_idea(action=match) for another item, or take_over=true on start",
		}}
	}
	return ideaError(err)
}

// checkAgentStatusEdit keeps every MCP caller on the backlog actions: a
// status edit to doing or done, with or without session_id, would bypass
// the claim and record the completion as the owner's.
func checkAgentStatusEdit(args ideaArgs) error {
	if args.Status == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(*args.Status)) {
	case string(domain.IdeaDoing):
		return refusalInvalid("an agent starts an idea with action=start (with session_id), not a status edit")
	case string(domain.IdeaDone):
		return refusalInvalid("an agent completes an idea with action=done, not a status edit")
	}
	return nil
}

// requireSessionID refuses start, release and defer without session_id:
// they record which agent session holds or noticed the work.
func requireSessionID(args ideaArgs, action string) error {
	if strings.TrimSpace(optionalString(args.SessionID)) != "" {
		return nil
	}
	return &RefusalError{Refusal: Refusal{
		Code:       RefusalInvalidArguments,
		Message:    action + " needs session_id: it records which agent session holds or noticed the work",
		TryInstead: "send session_id and harness from the session-start context",
	}}
}

// guardIdeaClaim refuses an MCP edit that would strip another holder's live
// claim. A backend without the backlog actions has no claims to guard.
func guardIdeaClaim(ctx context.Context, backend IdeaBackend, args ideaArgs, id, action string) error {
	backlog, ok := backend.(IdeaBacklogBackend)
	if !ok {
		return nil
	}
	if err := backlog.GuardIdeaClaim(ctx, id, ideaActor(args), action); err != nil {
		return ideaBacklogError(err)
	}
	return nil
}
