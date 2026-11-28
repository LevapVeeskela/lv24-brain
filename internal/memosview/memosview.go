// Package memosview is the snake_case memo row shared by the CLI JSON output
// and the local API, so the two frozen surfaces cannot drift.
package memosview

import (
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

// Row is the snake_case memo row. Body is present only where the surface
// includes it.
type Row struct {
	ID             string  `json:"id"`
	ProjectID      string  `json:"project_id"`
	Title          string  `json:"title"`
	EffectiveTitle string  `json:"effective_title"`
	Body           *string `json:"body,omitempty"`
	Author         string  `json:"author"`
	Harness        string  `json:"harness"`
	Source         string  `json:"source"`
	Links          Links   `json:"links"`
	Pinned         bool    `json:"pinned"`
	CreatedAt      *string `json:"created_at"`
	UpdatedAt      *string `json:"updated_at"`
	UpdatedBy      string  `json:"updated_by"`
	Path           string  `json:"path"`
}

// Links is the anchor block of the memo row; an absent anchor is "".
type Links struct {
	Idea   string `json:"idea"`
	Record string `json:"record"`
}

// Write is the single-memo envelope: {memo}.
type Write struct {
	Memo Row `json:"memo"`
}

// StoragePath is the stable logical path of a memo, independent of the data
// directory and the machine's separator.
func StoragePath(memo domain.Memo, trashed bool) string {
	dir := "memos"
	if trashed {
		dir = "trash/memos"
	}
	return "projects/" + memo.ProjectID + "/" + dir + "/" + memo.ID + ".md"
}

// RowOf renders one memo. Timestamps are RFC3339 UTC like the idea row.
func RowOf(memo domain.Memo, withBody, trashed bool) Row {
	var body *string
	if withBody {
		text := memo.Body
		body = &text
	}
	return Row{
		ID:             memo.ID,
		ProjectID:      memo.ProjectID,
		Title:          memo.Title,
		EffectiveTitle: memo.EffectiveTitle(),
		Body:           body,
		Author:         string(memo.Author),
		Harness:        memo.Harness,
		Source:         string(memo.Source),
		Links:          Links{Idea: memo.Links.Idea, Record: memo.Links.Record},
		Pinned:         memo.Pinned,
		CreatedAt:      ideasview.Time(memo.CreatedAt),
		UpdatedAt:      ideasview.Time(memo.UpdatedAt),
		UpdatedBy:      string(memo.UpdatedBy),
		Path:           StoragePath(memo, trashed),
	}
}

// Rows renders a page of memos.
func Rows(memos []domain.Memo, withBody, trashed bool) []Row {
	rows := make([]Row, 0, len(memos))
	for _, memo := range memos {
		rows = append(rows, RowOf(memo, withBody, trashed))
	}
	return rows
}
