package localapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/memosview"
)

// Memo list bounds from the local API contract. The app clamps a page to
// app.MaxMemoListLimit; the API serves smaller pages and a cursor.
const (
	memoListDefaultLimit = 100
	memoListMaxLimit     = 200
	memoCursorScope      = "memos"
)

// memoClientHeader names the calling surface. The desktop app sends
// "desktop"; every other caller is recorded as the api source.
const memoClientHeader = "X-Brain-Client"

// MemoService is the memo use-case surface the local API serves. It is exactly
// the app methods, so *app.App satisfies it without another adapter and every
// route reuses the store, redaction, limits and problem rows of the CLI.
type MemoService interface {
	ListMemos(context.Context, app.MemoListOptions) (app.MemoListResult, error)
	AddMemo(context.Context, app.MemoInput) (domain.Memo, error)
	GetMemo(context.Context, string) (domain.Memo, error)
	UpdateMemo(context.Context, app.MemoUpdateInput) (domain.Memo, error)
	TrashMemo(context.Context, string, string) (domain.Memo, error)
	RestoreMemo(context.Context, string, string) (domain.Memo, error)
}

// memoPage is the GET /v1/memos response.
type memoPage struct {
	Items      []memosview.Row     `json:"items"`
	Total      int                 `json:"total"`
	NextCursor string              `json:"next_cursor,omitempty"`
	Problems   []ideasview.Problem `json:"problems"`
}

// memoCreateRequest is POST /v1/memos. body is required (it may be empty when
// a title is given); every other field is optional.
type memoCreateRequest struct {
	ProjectID      string  `json:"project_id"`
	IdeaID         string  `json:"idea_id"`
	RecordID       string  `json:"record_id"`
	Title          string  `json:"title"`
	Body           *string `json:"body"`
	Pinned         bool    `json:"pinned"`
	CreatePersonal bool    `json:"create_personal"`
}

// memoPatchRequest is PATCH /v1/memos/{id}. expected_updated_at is required:
// the API never overwrites a memo blindly. Omitted fields are unchanged.
type memoPatchRequest struct {
	ExpectedUpdatedAt *string `json:"expected_updated_at"`
	Title             *string `json:"title"`
	Body              *string `json:"body"`
	Pinned            *bool   `json:"pinned"`
}

// memos serves GET and POST /v1/memos.
func (h *Handler) memos(w http.ResponseWriter, r *http.Request) {
	if h.opts.Memos == nil {
		unavailable(w)
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.listMemos(w, r)
	case http.MethodPost:
		h.createMemo(w, r)
	default:
		method(w, r, http.MethodGet, http.MethodPost)
	}
}

// memoRoute serves the id-addressed memo routes. There is no purge route:
// DELETE moves the file to the trash.
func (h *Handler) memoRoute(w http.ResponseWriter, r *http.Request, rest string) {
	if h.opts.Memos == nil {
		unavailable(w)
		return
	}
	parts, ok := pathParts(rest)
	if !ok || len(parts) == 0 || len(parts) > 2 {
		writeError(w, http.StatusNotFound, "not_found", "memo not found")
		return
	}
	if len(parts) == 2 {
		if parts[1] != "restore" {
			writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
			return
		}
		if !method(w, r, http.MethodPost) {
			return
		}
		h.restoreMemo(w, r, parts[0])
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.getMemo(w, r, parts[0])
	case http.MethodPatch:
		h.patchMemo(w, r, parts[0])
	case http.MethodDelete:
		h.trashMemo(w, r, parts[0])
	default:
		method(w, r, http.MethodGet, http.MethodPatch, http.MethodDelete)
	}
}

// listMemos maps the contract filters onto ListMemos. The cursor is bound to
// the query; the app's offset cursor never reaches the wire.
func (h *Handler) listMemos(w http.ResponseWriter, r *http.Request) {
	limit, ok := h.queryLimit(w, r, memoListDefaultLimit, memoListMaxLimit)
	if !ok {
		return
	}
	trashed, ok := memoStatusQuery(w, r)
	if !ok {
		return
	}
	pinned, ok := memoPinnedQuery(w, r)
	if !ok {
		return
	}
	opts := app.MemoListOptions{
		ProjectID: queryText(r, "project"),
		IdeaID:    queryText(r, "idea"),
		RecordID:  queryText(r, "record"),
		Query:     queryText(r, "q"),
		Pinned:    pinned,
		Trashed:   trashed,
		Limit:     limit,
	}
	filter := memoCursorFilter(opts)
	offset, ok := decodeCursor(memoCursorScope, queryText(r, "cursor"), filter)
	if !ok {
		writeError(w, http.StatusBadRequest, "validation", "cursor is not a cursor issued for this query")
		return
	}
	if offset > 0 {
		opts.Cursor = strconv.Itoa(offset)
	}
	result, err := h.opts.Memos.ListMemos(r.Context(), opts)
	if err != nil {
		h.writeMemoError(w, err)
		return
	}
	page := memoPage{
		Items:    memosview.Rows(result.Memos, true, trashed),
		Total:    result.Total,
		Problems: ideasview.Problems(h.opts.DataDir, result.Problems),
	}
	if next, err := strconv.Atoi(result.NextCursor); err == nil && next > 0 {
		page.NextCursor = encodeCursor(memoCursorScope, next, filter)
	}
	writeJSON(w, http.StatusOK, page)
}

// memoCursorFilter fingerprints every filter a cursor depends on. The page
// size is not part of it: a client may change limit between pages.
func memoCursorFilter(opts app.MemoListOptions) string {
	pinned := ""
	if opts.Pinned != nil {
		pinned = strconv.FormatBool(*opts.Pinned)
	}
	return filterFingerprint(memoCursorScope, opts.ProjectID, opts.IdeaID, opts.RecordID,
		opts.Query, pinned, strconv.FormatBool(opts.Trashed))
}

// createMemo writes one memo as the human author. The source is desktop only
// when the desktop app says so.
func (h *Handler) createMemo(w http.ResponseWriter, r *http.Request) {
	var body memoCreateRequest
	if !h.decode(w, r, &body) {
		return
	}
	if body.Body == nil {
		writeError(w, http.StatusBadRequest, "validation", "memo.body is required")
		return
	}
	memo, err := h.opts.Memos.AddMemo(r.Context(), app.MemoInput{
		ProjectID:      body.ProjectID,
		Title:          body.Title,
		Body:           *body.Body,
		IdeaID:         body.IdeaID,
		RecordID:       body.RecordID,
		Source:         string(memoSource(r)),
		Author:         domain.MemoAuthorHuman,
		Pinned:         body.Pinned,
		CreatePersonal: body.CreatePersonal,
	})
	if err != nil {
		h.writeMemoError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, memosview.Write{Memo: memosview.RowOf(memo, true, false)})
}

// getMemo returns one live memo with its body. A problem file is a conflict
// with its path and reason, never a zero memo.
func (h *Handler) getMemo(w http.ResponseWriter, r *http.Request, id string) {
	memo, err := h.opts.Memos.GetMemo(r.Context(), id)
	if err != nil {
		h.writeMemoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, memosview.Write{Memo: memosview.RowOf(memo, true, false)})
}

// patchMemo is always a compare-and-swap on updated_at. A stale revision is a
// 409 that carries the current memo.
func (h *Handler) patchMemo(w http.ResponseWriter, r *http.Request, id string) {
	var body memoPatchRequest
	if !h.decode(w, r, &body) {
		return
	}
	if body.ExpectedUpdatedAt == nil {
		writeError(w, http.StatusBadRequest, "validation", "expected_updated_at is required")
		return
	}
	expected, err := time.Parse(time.RFC3339, *body.ExpectedUpdatedAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation", "expected_updated_at must be an RFC3339 timestamp")
		return
	}
	if body.Title == nil && body.Body == nil && body.Pinned == nil {
		writeError(w, http.StatusBadRequest, "validation", "nothing to change; pass title, body or pinned")
		return
	}
	memo, err := h.opts.Memos.UpdateMemo(r.Context(), app.MemoUpdateInput{
		ID:                id,
		ExpectedUpdatedAt: expected,
		Title:             body.Title,
		Body:              body.Body,
		Pinned:            body.Pinned,
		Author:            domain.MemoAuthorHuman,
	})
	if err != nil {
		var revision *domain.RevisionConflictError
		if errors.As(err, &revision) {
			h.writeMemoConflict(w, r, id, revision)
			return
		}
		h.writeMemoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, memosview.Write{Memo: memosview.RowOf(memo, true, false)})
}

// writeMemoConflict re-reads the memo so the 409 carries the stored version.
// A failed re-read still answers 409 with the store's revision, never a 500.
func (h *Handler) writeMemoConflict(w http.ResponseWriter, r *http.Request, id string, revision *domain.RevisionConflictError) {
	envelope := apiError{
		Code:            "conflict",
		Message:         h.redact(revision.Error()),
		CurrentRevision: revision.CurrentRevision(),
	}
	if current, err := h.opts.Memos.GetMemo(r.Context(), id); err == nil {
		row := memosview.RowOf(current, true, false)
		envelope.Memo = &row
		// The re-read may be newer than the refused write saw; keep the
		// revision and the memo a consistent pair.
		if row.UpdatedAt != nil {
			envelope.CurrentRevision = *row.UpdatedAt
		}
	}
	writeJSON(w, http.StatusConflict, errorEnvelope{Error: envelope})
}

// trashMemo is the reversible soft delete: the file moves to the trash and is
// never removed.
func (h *Handler) trashMemo(w http.ResponseWriter, r *http.Request, id string) {
	if _, err := h.opts.Memos.TrashMemo(r.Context(), "", id); err != nil {
		h.writeMemoError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// restoreMemo brings one trashed memo back. A live file with the same id is a
// conflict, never overwritten.
func (h *Handler) restoreMemo(w http.ResponseWriter, r *http.Request, id string) {
	memo, err := h.opts.Memos.RestoreMemo(r.Context(), "", id)
	if err != nil {
		h.writeMemoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, memosview.Write{Memo: memosview.RowOf(memo, true, false)})
}

func (h *Handler) writeMemoError(w http.ResponseWriter, err error) {
	h.writeRecordFileError(w, err, "memo")
}

// memoSource is desktop only for the desktop app's header.
func memoSource(r *http.Request) domain.MemoSource {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get(memoClientHeader)), "desktop") {
		return domain.MemoSourceDesktop
	}
	return domain.MemoSourceAPI
}

// memoStatusQuery reads status=active|trashed; the result is Trashed.
func memoStatusQuery(w http.ResponseWriter, r *http.Request) (bool, bool) {
	switch strings.ToLower(queryText(r, "status")) {
	case "", "active":
		return false, true
	case "trashed":
		return true, true
	default:
		writeError(w, http.StatusBadRequest, "validation", "status must be active or trashed")
		return false, false
	}
}

// memoPinnedQuery reads the optional tri-state pinned filter: omitted lists
// both.
func memoPinnedQuery(w http.ResponseWriter, r *http.Request) (*bool, bool) {
	var pinned bool
	switch strings.ToLower(queryText(r, "pinned")) {
	case "":
		return nil, true
	case "1", "true", "yes":
		pinned = true
	case "0", "false", "no":
		pinned = false
	default:
		writeError(w, http.StatusBadRequest, "validation", "pinned must be 1 or 0")
		return nil, false
	}
	return &pinned, true
}
