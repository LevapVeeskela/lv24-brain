package ports

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// RecordMemo is the record kind of a memo (a personal scratch note). Like an
// idea it has dedicated verbs (`brain memo rm|restore`) and is not handled by
// the generic record commands; it is excluded from default retrieval and from
// a default export.
const RecordMemo = "memo"

// MemoFilter narrows ListMemos.
//
// ProjectID empty lists every registered project plus orphan
// projects/*/memos directories. IdeaID and RecordID keep memos anchored to
// exactly that id. Pinned nil keeps both; otherwise only memos with that pin
// state. Query is a case-insensitive substring over title and body. Trashed
// lists projects/<id>/trash/memos instead of the live directory.
//
// Paging: Cursor is the decimal offset into the filtered, ordered list (empty
// is 0; anything else is a validation error) and Limit <= 0 means no store
// limit. ListMemos returns the total before paging, so the next cursor is
// offset + len(items) while it is below total.
type MemoFilter struct {
	ProjectID string
	IdeaID    string
	RecordID  string
	Query     string
	Pinned    *bool
	Trashed   bool
	Limit     int
	Cursor    string
}

// MemoStore is the optional persistence capability for memos. Like IdeaStore
// it is separate from Store; the app type-asserts it.
//
// A store accepts only a concrete registered project id and never invents or
// registers a project. Redaction happens in the app before a write; the store
// never logs a memo body.
type MemoStore interface {
	// AppendMemo writes one new memo file create-only at
	// projects/<project>/memos/<id>.md. It sets created_at/updated_at when
	// zero, defaults updated_by to author, allocates an id with
	// domain.NewMemoID(createdAt, memo.EffectiveTitle()) when empty and refuses
	// an existing id (domain.ErrTargetExists). A supplied id whose date part
	// is not the UTC date of a supplied created_at is a validation error; it
	// is never regenerated. It returns the memo as stored.
	AppendMemo(ctx context.Context, memo domain.Memo) (domain.Memo, error)
	// ListMemos returns the page of memos matching filter and the total
	// number of matches. Order: pinned first, updated_at descending, id
	// ascending. Unparsable files are skipped and reported by Problems.
	ListMemos(ctx context.Context, filter MemoFilter) (items []domain.Memo, total int, err error)
	// GetMemo finds a live memo by its globally unique id. A problem file
	// returns a domain.ProblemError instead of a zero memo.
	GetMemo(ctx context.Context, id string) (domain.Memo, error)
	// MutateMemo is the atomic read-modify-write of one memo with the same
	// lock and compare-and-swap semantics as IdeaStore.MutateIdea: a non-zero
	// expectedUpdatedAt that differs from the stored updated_at returns
	// domain.RevisionConflictError and writes nothing. The id, project,
	// author, harness, source and created_at are preserved (a project change
	// is refused: memos never move); updated_at advances by at least one
	// second. An error from mutate is returned as is. Like MutateIdea (and
	// AppendMemo), a committed write that cannot be read back returns the memo
	// as written together with the error; on every other error it is zero.
	MutateMemo(ctx context.Context, id string, expectedUpdatedAt time.Time, mutate func(*domain.Memo) error) (domain.Memo, error)
	// TrashMemo moves a live memo to projects/<project>/trash/memos/ byte for
	// byte. A problem file is never moved.
	TrashMemo(ctx context.Context, projectID, id string) error
	// RestoreMemo moves a trashed memo back. The project must be registered.
	// ErrNotFound when the trash has no such memo; ErrTargetExists (a
	// conflict) when a live file already uses the id, and then neither file
	// is touched. A trash file that is not a valid memo, or an id live in
	// another project, is a domain.ProblemError and nothing moves.
	RestoreMemo(ctx context.Context, projectID, id string) error
}
