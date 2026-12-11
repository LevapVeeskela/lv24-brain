package app

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// takeawayGlobalIndexProject is the index project of a global takeaway (empty
// project id). The index requires a project id, and a real project id may
// contain only letters, digits, dot, underscore and dash, so a value with a
// colon can never name a registered project; the "takeaway:" prefix also
// keeps it apart from the connector projects of dumps and items
// ("mail:<account>", "connection:<id>"). A lessons query for a project adds
// it through ports.Query.AlsoProjectIDs, and a hit whose ProjectID equals it
// is a global takeaway (empty project id).
const takeawayGlobalIndexProject = "takeaway:global"

// takeawayIndexProjectID is the index project of a takeaway's project id.
func takeawayIndexProjectID(projectID string) string {
	if projectID == "" {
		return takeawayGlobalIndexProject
	}
	return projectID
}

// takeawayStore returns the takeaway store wrapped so every committed write is
// projected into the search index. Without a takeaway store (a runtime
// that wires none) it reports domain.ErrUnsupported.
func (a *App) takeawayStore() (ports.TakeawayStore, error) {
	if a.deps.Takeaways == nil {
		return nil, fmt.Errorf("takeaways: %w (no takeaway store)", domain.ErrUnsupported)
	}
	return indexedTakeawayStore{app: a, store: a.deps.Takeaways}, nil
}

// indexedTakeawayStore is the takeaway store as the use cases see it: reads
// pass through, and a committed create or mutation upserts the takeaway
// document. A failed upsert marks the index dirty (the next search repairs it)
// and is reported as "written but not indexed", never as a failed write.
type indexedTakeawayStore struct {
	app   *App
	store ports.TakeawayStore
}

var _ ports.TakeawayStore = indexedTakeawayStore{}

func (s indexedTakeawayStore) CreateTakeaway(ctx context.Context, takeaway domain.Takeaway) (domain.Takeaway, error) {
	stored, err := s.store.CreateTakeaway(ctx, takeaway)
	if err != nil || stored.ID == "" {
		return stored, err
	}
	return stored, s.app.afterTakeawayWrite(ctx, stored)
}

func (s indexedTakeawayStore) GetTakeaway(ctx context.Context, projectID, id string) (domain.Takeaway, error) {
	return s.store.GetTakeaway(ctx, projectID, id)
}

// MutateTakeaway projects the takeaway whenever the store returns one: after a
// clean write, and after a committed write it could not read back (the store
// returns the takeaway as written together with that error).
func (s indexedTakeawayStore) MutateTakeaway(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Takeaway) error) (domain.Takeaway, error) {
	stored, err := s.store.MutateTakeaway(ctx, projectID, id, expectedUpdatedAt, mutate)
	if stored.ID == "" {
		return stored, err
	}
	if indexErr := s.app.afterTakeawayWrite(ctx, stored); err == nil && indexErr != nil {
		return stored, indexErr
	}
	return stored, err
}

func (s indexedTakeawayStore) ListTakeaways(ctx context.Context, filter ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	return s.store.ListTakeaways(ctx, filter)
}

// afterTakeawayWrite projects a written takeaway into the search index, where
// only an explicit takeaway kind filter finds it. The error never carries the
// takeaway text.
func (a *App) afterTakeawayWrite(ctx context.Context, takeaway domain.Takeaway) error {
	if a.deps.Index == nil {
		return nil
	}
	if err := a.upsertIndex(ctx, takeawayDocument(takeaway)); err != nil {
		return fmt.Errorf("takeaway %s was written but the search index update failed: %w", takeaway.ID, err)
	}
	return nil
}

// takeawayDocument projects one takeaway into the search index under kind
// takeaway: title = trigger and body = recommendation, a newline and the
// body text, so the full-text match of a task description against the
// trigger and the recommendation uses the existing search. The takeaway
// columns are polarity and the helpful counters; the generic columns carry
// the review status, scope, category (subtype), seen (occurrences),
// confidence, origin and trust. Default search and context exclude the kind
// (retrievalExcludedKinds, defaultSearchExcludedKinds).
func takeawayDocument(takeaway domain.Takeaway) ports.Document {
	project := takeawayIndexProjectID(takeaway.ProjectID)
	body := takeaway.Recommendation
	if takeaway.Body != "" {
		body += "\n" + takeaway.Body
	}
	return ports.Document{
		ID:               indexKey(project, takeaway.ID),
		ProjectID:        project,
		Kind:             ports.RecordTakeaway,
		Title:            takeaway.Trigger,
		Body:             body,
		UpdatedAt:        takeaway.UpdatedAt,
		ContentUpdatedAt: takeaway.UpdatedAt,
		ValidFrom:        takeaway.CreatedAt,
		Status:           string(takeaway.Status),
		Confidence:       takeaway.Confidence,
		Origin:           string(takeaway.Origin),
		Trust:            string(takeaway.Trust),
		Subtype:          string(takeaway.Category),
		Scope:            string(takeaway.Scope),
		Occurrences:      takeaway.Seen,
		Polarity:         string(takeaway.Polarity),
		HelpfulUp:        takeaway.Helpful.Up,
		HelpfulDown:      takeaway.Helpful.Down,
	}
}

// indexTakeaways upserts every readable takeaway: every registered project,
// orphan projects/*/takeaways directories and global/takeaways. Problem files
// are skipped, never indexed or deleted.
func (a *App) indexTakeaways(ctx context.Context, upsert func(ports.Document) error) (int, error) {
	if a.deps.Takeaways == nil {
		return 0, nil
	}
	takeaways, _, err := a.deps.Takeaways.ListTakeaways(ctx, ports.TakeawayFilter{})
	if err != nil {
		return 0, fmt.Errorf("list takeaways: %w", err)
	}
	for index, takeaway := range takeaways {
		if err := upsert(takeawayDocument(takeaway)); err != nil {
			return index, fmt.Errorf("index takeaway %s: %w", takeaway.ID, err)
		}
	}
	return len(takeaways), nil
}

// retrievalExcludedKinds is ports.RetrievalExcludedKinds plus the takeaway
// kind. Takeaways reach context only through the dedicated lessons layer, so
// default retrieval leaves them out whether or not the kind registry lists
// them.
func retrievalExcludedKinds() []string {
	return withKind(ports.RetrievalExcludedKinds(), ports.RecordTakeaway)
}

// defaultSearchExcludedKinds is ports.DefaultSearchExcludedKinds plus the
// takeaway kind: a takeaway needs an explicit kind filter.
func defaultSearchExcludedKinds() []string {
	return withKind(ports.DefaultSearchExcludedKinds(), ports.RecordTakeaway)
}

// withKind returns kinds with kind appended once.
func withKind(kinds []string, kind string) []string {
	if slices.Contains(kinds, kind) {
		return kinds
	}
	return append(slices.Clone(kinds), kind)
}
