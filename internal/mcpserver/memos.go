package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/memosview"
)

// Memo limits of the MCP surface. The app pages up to MaxMemoListLimit; one MCP
// answer stays small and the caller follows next_cursor.
const (
	memoDefaultListLimit = 50
	memoMaxListLimit     = 200
	// memoPersonalProject is the project a memo without an anchor belongs to.
	memoPersonalProject = "personal"
)

var (
	memoActions = []string{"add", "list", "get", "update", "rm", "restore", "pin", "unpin"}
	// memoReadActions are the actions a read-only server keeps.
	memoReadActions = []string{"list", "get"}
	// memoWriteActions are the actions a read-only server refuses. There is no
	// purge: rm only moves a memo to trash.
	memoWriteActions = []string{"add", "update", "rm", "restore", "pin", "unpin"}
)

// MemoAddInput is one brain_memo(action=add) request after argument parsing.
// The author (agent) and the source (mcp) are not caller input: the backend
// sets them.
type MemoAddInput struct {
	ProjectID      string
	Title          string
	Body           string
	IdeaID         string
	RecordID       string
	Harness        string
	Pinned         bool
	CreatePersonal bool
}

// MemoUpdateInput edits one memo. Nil means unchanged. ExpectedUpdatedAt is the
// revision the caller read; the app requires it to edit a human memo.
type MemoUpdateInput struct {
	ID                string
	ExpectedUpdatedAt time.Time
	Title             *string
	Body              *string
	Pinned            *bool
}

// MemoListQuery narrows brain_memo(action=list).
type MemoListQuery struct {
	ProjectID string
	IdeaID    string
	RecordID  string
	Query     string
	Pinned    *bool
	Trashed   bool
	Limit     int
	Cursor    string
}

// MemoProblem is one memo file the store skipped.
type MemoProblem = ideasview.Problem

// MemoList is one page of memos. Total counts every match before paging.
type MemoList struct {
	Memos      []domain.Memo
	Problems   []MemoProblem
	Total      int
	NextCursor string
}

// MemoBackend is implemented by backends that serve memos. It is separate from
// Backend so a server without the memo store keeps the rest of the surface.
type MemoBackend interface {
	AddMemo(ctx context.Context, in MemoAddInput) (domain.Memo, error)
	ListMemos(ctx context.Context, in MemoListQuery) (MemoList, error)
	GetMemo(ctx context.Context, id string) (domain.Memo, error)
	UpdateMemo(ctx context.Context, in MemoUpdateInput) (domain.Memo, error)
	TrashMemo(ctx context.Context, projectID, id string) (domain.Memo, error)
	RestoreMemo(ctx context.Context, projectID, id string) (domain.Memo, error)
}

// memoArgs is one brain_memo request. Pointer fields distinguish "omitted"
// from an explicit empty value.
type memoArgs struct {
	Action            string  `json:"action"`
	ID                string  `json:"id"`
	Title             *string `json:"title"`
	Body              *string `json:"body"`
	Project           *string `json:"project"`
	Idea              *string `json:"idea"`
	Record            *string `json:"record"`
	Harness           *string `json:"harness"`
	SessionID         *string `json:"session_id"`
	Pinned            *bool   `json:"pinned"`
	ExpectedUpdatedAt *string `json:"expected_updated_at"`
	CreatePersonal    bool    `json:"create_personal"`
	Query             *string `json:"query"`
	Trashed           bool    `json:"trashed"`
	Limit             int     `json:"limit"`
	Cursor            *string `json:"cursor"`
}

// memoHandler runs one brain_memo action.
type memoHandler func(s *Server, ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error)

// memoDispatch is the single action table of brain_memo. Every key must be in
// memoReadActions or memoWriteActions (TestEveryDispatchedActionIsListed), so a
// read-only server cannot miss a mutating action.
var memoDispatch = map[string]memoHandler{
	"add":     (*Server).memoAdd,
	"list":    (*Server).memoList,
	"get":     (*Server).memoGet,
	"update":  (*Server).memoUpdate,
	"rm":      (*Server).memoTrash,
	"restore": (*Server).memoRestore,
	"pin": func(s *Server, ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
		return s.memoPin(ctx, backend, args, true)
	},
	"unpin": func(s *Server, ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
		return s.memoPin(ctx, backend, args, false)
	},
}

func (s *Server) memoTool() tool {
	return tool{
		Name: "brain_memo",
		Annotations: Annotations{
			Title: "Manage personal memos", ReadOnlyHint: false, DestructiveHint: false,
			IdempotentHint: false, OpenWorldHint: false,
		},
		Description: "Personal scratch notes (memos), separate from curated records: not part of brain_context or " +
			"default brain_search. Write one only when the user asks to jot something down; never paste secrets. " +
			"Actions: add, list, get, update, rm, restore, pin, unpin. Memos you write are marked author=agent. " +
			"Editing a memo written by a human needs expected_updated_at (the updated_at you read with get); " +
			"a stale value is refused with the current one, so re-read and retry. A memo without a project goes " +
			"to the personal project, which is created only with create_personal=true. `rm` moves to trash and " +
			"`restore` undoes it; nothing is purged over MCP.",
		InputSchema: objectSchema([]string{"action"}, withOptionalAttribution(map[string]any{
			"action":              enumProp("Action to run.", memoActions),
			"id":                  stringProp("Globally unique memo id (get, update, rm, restore, pin, unpin)."),
			"title":               stringProp("Memo title, at most 200 code points; may be empty when there is a body (add, update)."),
			"body":                stringProp("Markdown body, at most 64 KiB (add, update)."),
			"project":             stringProp("Project id, alias or checkout path (add, list; optional for restore). Omit on add to use the idea's project, else personal."),
			"idea":                stringProp("Idea id the memo is anchored to (add; filter on list)."),
			"record":              stringProp("Record id the memo is anchored to (add; filter on list)."),
			"pinned":              boolProp("add: create the memo pinned; update: set the pin; list: keep only pinned (true) or unpinned (false) memos."),
			"expected_updated_at": stringProp("RFC3339 updated_at the caller read; required to edit (update, pin, unpin) a memo written by a human."),
			"create_personal":     boolProp("Confirm creating the personal project when it does not exist (add)."),
			"query":               stringProp("Case-insensitive substring filter (list)."),
			"trashed":             boolProp("List the trash instead of live memos (list)."),
			"limit":               intProp("Page size for list, default 50, max 200.", 0),
			"cursor":              stringProp("next_cursor of the previous list page (list)."),
		}, "Optional agent harness that wrote the memo, for example opencode (write actions; at most 64 bytes); add stores it on the memo.")),
		OutputSchema: memoOutputSchema(),
		Limits: map[string]int{
			"list_limit":  memoMaxListLimit,
			"title_chars": domain.MaxMemoTitleChars,
			"body_bytes":  domain.MaxMemoBodyBytes,
		},
		ReadActions:  memoReadActions,
		WriteActions: memoWriteActions,
		run:          s.memo,
	}
}

// memoOutputSchema is the envelope of every action; one typed group is present
// under the key its action promises.
func memoOutputSchema() map[string]any {
	row := objectProp("Memo row in the contract snake_case shape; list rows omit the body.")
	return outputObject(map[string]any{
		"memo":        row,
		"memos":       arrayProp("Memo rows, without bodies.", row),
		"problems":    arrayProp("Memo files the store skipped (path, kind, reason).", objectProp("One problem row.")),
		"total":       intProp("Matches before paging.", 0),
		"next_cursor": stringProp("Pass as cursor for the next page; empty on the last page."),
		"id":          stringProp("Memo id."),
		"trashed":     boolProp("The memo moved to trash."),
	})
}

// memo dispatches one brain_memo call.
func (s *Server) memo(ctx context.Context, raw json.RawMessage) (toolResult, error) {
	var args memoArgs
	if err := decodeArgs(raw, &args); err != nil {
		return toolResult{}, err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		return toolResult{}, refusalInvalid("action is required (" + strings.Join(memoActions, ", ") + ")")
	}
	backend, ok := s.backend.(MemoBackend)
	if !ok {
		return toolResult{}, unsupportedBackend("brain_memo", "brain memo in a shell")
	}
	handler, known := memoDispatch[action]
	if !known {
		return toolResult{}, refusalInvalidf("unknown action %q (%s)", action, strings.Join(memoActions, ", "))
	}
	if _, _, err := optionalAttribution("brain_memo", action, slices.Contains(memoWriteActions, action), args.SessionID, args.Harness); err != nil {
		return toolResult{}, err
	}
	return handler(s, ctx, backend, args)
}

func (s *Server) memoAdd(ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
	projectID, err := s.memoAddProject(ctx, optionalString(args.Project), optionalString(args.Idea))
	if err != nil {
		return toolResult{}, err
	}
	memo, err := backend.AddMemo(ctx, MemoAddInput{
		ProjectID:      projectID,
		Title:          optionalString(args.Title),
		Body:           optionalRaw(args.Body),
		IdeaID:         optionalString(args.Idea),
		RecordID:       optionalString(args.Record),
		Harness:        optionalString(args.Harness),
		Pinned:         args.Pinned != nil && *args.Pinned,
		CreatePersonal: args.CreatePersonal,
	})
	if err != nil {
		return toolResult{}, memoError(err, "")
	}
	return memoWriteResult(memo), nil
}

// memoAddProject resolves the project an add will write and enforces the
// allowlist and the write scope on it. An explicit project resolves itself; an
// idea anchor without a project uses the idea's project; otherwise the memo
// belongs to the personal project, which the app resolves (and creates only on
// confirmation) once the policy has allowed it.
func (s *Server) memoAddProject(ctx context.Context, selector, ideaID string) (string, error) {
	if selector != "" {
		target, err := s.writeTarget(ctx, selector)
		if err != nil {
			return "", err
		}
		return target.ID, nil
	}
	if ideaID != "" {
		ideas, ok := s.backend.(IdeaBackend)
		if !ok {
			return "", refusalInvalid("project is required with idea on this backend")
		}
		idea, err := ideas.GetIdea(ctx, ideaID)
		if err != nil {
			return "", ideaError(err)
		}
		if err := s.checkMemoWriteProject(idea.ProjectID); err != nil {
			return "", err
		}
		return idea.ProjectID, nil
	}
	if err := s.checkMemoWriteProject(memoPersonalProject); err != nil {
		return "", personalScopeHint(err, s.policy.DefaultProject)
	}
	return "", nil
}

// personalScopeHint rewrites the hint of a write-scope refusal of an add that
// named no project: the caller most likely meant the checkout's project, so
// the hint says to pass it before suggesting --allow-write.
func personalScopeHint(err error, defaultProject string) error {
	var refused *RefusalError
	if defaultProject == "" || !errors.As(err, &refused) || refused.Code != RefusalUnsupported {
		return err
	}
	hinted := *refused
	hinted.TryInstead = fmt.Sprintf("pass project=%q to write the memo to this checkout's project; "+
		"without a project it goes to %s, which is outside the write scope (or start brain mcp with --allow-write)",
		defaultProject, memoPersonalProject)
	return &hinted
}

func (s *Server) checkMemoWriteProject(projectID string) error {
	if err := s.policy.checkProject(projectID); err != nil {
		return err
	}
	return s.policy.checkWrite(projectID)
}

func (s *Server) memoList(ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
	limit := args.Limit
	if limit == 0 {
		limit = memoDefaultListLimit
	}
	if limit < 0 || limit > memoMaxListLimit {
		return toolResult{}, refusalInvalidf("limit must be between 1 and %d", memoMaxListLimit)
	}
	projectID, err := s.optionalProject(ctx, optionalString(args.Project))
	if err != nil {
		return toolResult{}, err
	}
	list, err := backend.ListMemos(ctx, MemoListQuery{
		ProjectID: projectID,
		IdeaID:    optionalString(args.Idea),
		RecordID:  optionalString(args.Record),
		Query:     optionalString(args.Query),
		Pinned:    args.Pinned,
		Trashed:   args.Trashed,
		Limit:     limit,
		Cursor:    optionalString(args.Cursor),
	})
	if err != nil {
		return toolResult{}, memoError(err, "")
	}
	memos := list.Memos
	if len(memos) > limit {
		memos = memos[:limit]
	}
	problems := list.Problems
	if problems == nil {
		problems = []MemoProblem{}
	}
	total := list.Total
	if total == 0 {
		total = len(memos)
	}
	text := fmt.Sprintf("%d memo(s)", total)
	for _, memo := range memos {
		text += "\n" + memoLine(memo)
	}
	if len(problems) > 0 {
		text += fmt.Sprintf("\nproblems: %d (resolve in git)", len(problems))
	}
	return toolResult{
		Text: text,
		Structured: memoListOutput{
			Memos:      memosview.Rows(memos, false, args.Trashed),
			Problems:   problems,
			Total:      total,
			NextCursor: list.NextCursor,
		},
	}, nil
}

func (s *Server) memoGet(ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	memo, err := backend.GetMemo(ctx, id)
	if err != nil {
		return toolResult{}, memoError(err, id)
	}
	// The id is global, so the stored project, not a selector, is what the read
	// policy must check.
	if err := s.policy.checkProject(memo.ProjectID); err != nil {
		return toolResult{}, err
	}
	return memoWriteResult(memo), nil
}

func (s *Server) memoUpdate(ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
	if args.Title == nil && args.Body == nil && args.Pinned == nil {
		return toolResult{}, refusalInvalid("update needs title, body or pinned")
	}
	return s.memoEdit(ctx, backend, args, args.Title, args.Body, args.Pinned)
}

func (s *Server) memoPin(ctx context.Context, backend MemoBackend, args memoArgs, pinned bool) (toolResult, error) {
	return s.memoEdit(ctx, backend, args, nil, nil, &pinned)
}

// memoEdit runs an update after the live memo's project passed the read and
// write policy. expected_updated_at passes through untouched: the app decides
// when an agent edit of a human memo needs it.
func (s *Server) memoEdit(ctx context.Context, backend MemoBackend, args memoArgs, title, body *string, pinned *bool) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	expected, err := parseMemoRevision(optionalString(args.ExpectedUpdatedAt))
	if err != nil {
		return toolResult{}, err
	}
	if _, err := s.checkMemoLiveWrite(ctx, backend, id); err != nil {
		return toolResult{}, err
	}
	memo, err := backend.UpdateMemo(ctx, MemoUpdateInput{
		ID: id, ExpectedUpdatedAt: expected, Title: title, Body: body, Pinned: pinned,
	})
	if err != nil {
		return toolResult{}, memoError(err, id)
	}
	return memoWriteResult(memo), nil
}

func (s *Server) memoTrash(ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	memo, err := s.checkMemoLiveWrite(ctx, backend, id)
	if err != nil {
		return toolResult{}, err
	}
	if _, err := backend.TrashMemo(ctx, memo.ProjectID, id); err != nil {
		return toolResult{}, memoError(err, id)
	}
	return toolResult{
		Text:       "trashed " + id,
		Structured: memoTrashOutput{ID: id, Trashed: true},
	}, nil
}

func (s *Server) memoRestore(ctx context.Context, backend MemoBackend, args memoArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	projectID, err := s.restoreProject(ctx, optionalString(args.Project), "brain_memo(action=restore)")
	if err != nil {
		return toolResult{}, err
	}
	memo, err := backend.RestoreMemo(ctx, projectID, id)
	if err != nil {
		return toolResult{}, memoError(err, id)
	}
	return memoWriteResult(memo), nil
}

// checkMemoLiveWrite resolves the memo first and enforces both the read
// allowlist and the write scope on its stored project.
func (s *Server) checkMemoLiveWrite(ctx context.Context, backend MemoBackend, id string) (domain.Memo, error) {
	memo, err := backend.GetMemo(ctx, id)
	if err != nil {
		return domain.Memo{}, memoError(err, id)
	}
	if err := s.checkMemoWriteProject(memo.ProjectID); err != nil {
		return domain.Memo{}, err
	}
	return memo, nil
}

// parseMemoRevision parses the CAS token; empty means "not provided".
func parseMemoRevision(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, refusalInvalid("expected_updated_at must be the RFC3339 updated_at returned by get")
	}
	return at, nil
}

// memoWriteResult renders one memo with its body. The body goes to the caller
// only; it is never logged.
func memoWriteResult(memo domain.Memo) toolResult {
	text := memoLine(memo)
	if strings.TrimSpace(memo.Body) != "" {
		text += "\n" + memo.Body
	}
	return toolResult{Text: text, Structured: memosview.Write{Memo: memosview.RowOf(memo, true, false)}}
}

// memoLine renders id, pin marker, title and project; no body.
func memoLine(memo domain.Memo) string {
	line := memo.ID
	if memo.Pinned {
		line += " [pinned]"
	}
	return fmt.Sprintf("%s %s (%s, %s)", line, memo.EffectiveTitle(), memo.ProjectID, memo.Author)
}

// memoListOutput is one page of memos.
type memoListOutput struct {
	Memos      []memosview.Row `json:"memos"`
	Problems   []MemoProblem   `json:"problems"`
	Total      int             `json:"total"`
	NextCursor string          `json:"next_cursor"`
}

// memoTrashOutput is the reversible remove result.
type memoTrashOutput struct {
	ID      string `json:"id"`
	Trashed bool   `json:"trashed"`
}

// memoError maps memo failures to refusals with an actionable next step. A
// problem file falls through to the shared non-retryable conflict mapping.
func memoError(err error, id string) error {
	var revision *domain.RevisionConflictError
	if errors.As(err, &revision) {
		return &RefusalError{Refusal: Refusal{
			Code:    RefusalConflict,
			Message: err.Error(),
			TryInstead: "re-read the memo with brain_memo(action=get" + memoIDHint(id) +
				"), then retry with expected_updated_at set to its updated_at",
			CurrentRevision: revision.CurrentRevision(),
			Retryable:       true,
		}}
	}
	var validation *domain.ValidationError
	if errors.As(err, &validation) && validation.Field == "memo.project" {
		return &RefusalError{Refusal: Refusal{
			Code:       RefusalInvalidArguments,
			Message:    err.Error(),
			TryInstead: "pass project, or create_personal=true to create the personal project",
		}}
	}
	if errors.Is(err, domain.ErrNotFound) {
		return &RefusalError{Refusal: Refusal{
			Code:       RefusalNotFound,
			Message:    err.Error(),
			TryInstead: "brain_memo(action=list) shows ids; brain_memo(action=add) captures a new one",
		}}
	}
	return err
}

func memoIDHint(id string) string {
	if id == "" {
		return ""
	}
	return ", id=" + id
}
