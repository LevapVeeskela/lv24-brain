package httpapi

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// CountMine counts the caller's own rows for GET /v1/stats/mine.
func (m *MemoryStore) CountMine(_ context.Context, filter MyStatsFilter) (MyStats, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var stats MyStats
	own := func(projectID, createdBy string) bool {
		return createdBy == filter.UserID && filter.counts(projectID)
	}
	for _, record := range m.notes {
		if own(record.ProjectID, record.CreatedBy) {
			stats.Notes++
		}
	}
	for _, record := range m.decisions {
		if own(record.ProjectID, record.CreatedBy) {
			stats.Decisions++
		}
	}
	for _, record := range m.attempts {
		if own(record.ProjectID, record.CreatedBy) {
			stats.Attempts++
		}
	}
	for _, record := range m.handoffs {
		if own(record.ProjectID, record.CreatedBy) {
			stats.Handoffs++
		}
	}
	if m.program != nil {
		for _, takeaway := range m.program.takeaways {
			if takeaway.CreatedBy != filter.UserID || (takeaway.ProjectID == "" && filter.Limited) ||
				(takeaway.ProjectID != "" && !filter.counts(takeaway.ProjectID)) {
				continue
			}
			stats.Takeaways++
			if takeaway.Status == domain.TakeawayProposed {
				stats.TakeawaysProposed++
			}
		}
	}
	if m.work != nil {
		for _, session := range m.work.sessions {
			if own(session.ProjectID, session.UserID) && !session.StartedAt.Before(filter.SessionsSince) {
				stats.Sessions++
			}
		}
	}
	return stats, nil
}
