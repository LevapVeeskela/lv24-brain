package exchange

import (
	"context"
	"errors"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Ideas and memos are opt-in export kinds (brain export --include-ideas /
// --include-memos). Import stores them through the optional IdeaStore and
// MemoStore capabilities with the same create-only model as the other kinds:
// an id already stored with the same content is unchanged, anything else
// under that id is a conflict, and nothing is overwritten.

func isOptInKind(kind string) bool {
	return kind == ports.RecordIdea || kind == ports.RecordMemo || kind == ports.RecordSession
}

// optInImportable reports whether dst can store the line and the line is a
// valid record. The plan calls it before any write, so an unsupported store
// or a malformed line becomes a skipped row instead of a failed, half-applied
// run.
func optInImportable(dst Source, re RecordEntry) bool {
	switch re.Kind {
	case ports.RecordIdea:
		if _, ok := any(dst).(ports.IdeaStore); !ok || re.Idea == nil {
			return false
		}
		idea := entryToIdea(re)
		return domain.IsRecordID(ports.RecordIdea, idea.ID) && idea.Validate() == nil
	case ports.RecordMemo:
		if _, ok := any(dst).(ports.MemoStore); !ok || re.Memo == nil {
			return false
		}
		memo := entryToMemo(re)
		return domain.IsRecordID(ports.RecordMemo, memo.ID) && memo.Validate() == nil
	case ports.RecordSession:
		return sessionImportable(dst, re)
	}
	return false
}

// conflictMarker is a stored record that can never match a bundle hash: the
// id exists in another project or as a problem file, so creating it would
// duplicate a globally unique id.
var conflictMarker = RecordEntry{ContentHash: "conflict"}

// findExistingOptIn renders a stored idea or memo like export does. Ids are
// global, so a hit in another project or an unreadable file is a conflict.
func findExistingOptIn(ctx context.Context, dst Source, projectID, kind, id string) (*RecordEntry, error) {
	var (
		entry   RecordEntry
		project string
		err     error
	)
	switch kind {
	case ports.RecordIdea:
		store, ok := any(dst).(ports.IdeaStore)
		if !ok {
			return nil, nil
		}
		var idea domain.Idea
		idea, err = store.GetIdea(ctx, id)
		entry, project = ideaToEntry(idea), idea.ProjectID
	case ports.RecordMemo:
		store, ok := any(dst).(ports.MemoStore)
		if !ok {
			return nil, nil
		}
		var memo domain.Memo
		memo, err = store.GetMemo(ctx, id)
		entry, project = memoToEntry(memo), memo.ProjectID
	default:
		return nil, nil
	}
	var problem *domain.ProblemError
	switch {
	case errors.As(err, &problem):
		marker := conflictMarker
		return &marker, nil
	case errors.Is(err, domain.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	}
	if project != projectID {
		marker := conflictMarker
		return &marker, nil
	}
	// The bundle hash covers the key, as export sets it before hashing.
	entry.Key = recordKey(entry.ProjectID, entry.Kind, entry.ID)
	return &entry, nil
}

func entryToIdea(re RecordEntry) domain.Idea {
	idea := domain.Idea{
		ID:        re.ID,
		ProjectID: re.ProjectID,
		Title:     re.Title,
		Body:      re.Body,
		Tags:      re.Tags,
		CreatedAt: re.CreatedAt,
		UpdatedAt: re.UpdatedAt,
	}
	idea.Provenance = re.Provenance.Normalized()
	idea.Validity = re.Validity
	idea.Taxonomy = re.Taxonomy
	idea.Relations = re.Relations
	if fields := re.Idea; fields != nil {
		idea.Status = fields.Status
		idea.Priority = fields.Priority
		idea.DueAt = fields.DueAt
		idea.DueDate = fields.DueDate
		idea.RemindBeforeMinutes = fields.RemindBeforeMinutes
		idea.CompletionNote = fields.CompletionNote
		idea.CompletedAt = fields.CompletedAt
		idea.Source = fields.Source
	}
	return idea
}

func entryToMemo(re RecordEntry) domain.Memo {
	memo := domain.Memo{
		ID:        re.ID,
		ProjectID: re.ProjectID,
		Title:     re.Title,
		Body:      re.Body,
		Pinned:    re.Pinned,
		CreatedAt: re.CreatedAt,
		UpdatedAt: re.UpdatedAt,
	}
	if fields := re.Memo; fields != nil {
		memo.Author = fields.Author
		memo.UpdatedBy = fields.UpdatedBy
		memo.Harness = fields.Harness
		memo.Source = fields.Source
		memo.Links = fields.Links
	}
	return memo
}
