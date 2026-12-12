package httpapi

import (
	"context"
	"net/http"
	"slices"
	"time"
)

// MyStatsFilter scopes the counts of GET /v1/stats/mine: the rows UserID
// created, outside the Unreadable projects and, when Limited, inside Allowed
// (a token's project allow-list; a takeaway without a project counts only
// when not Limited). Sessions count from SessionsSince on.
type MyStatsFilter struct {
	UserID        string
	Unreadable    []string
	Allowed       []string
	Limited       bool
	SessionsSince time.Time
}

// MyStats are the counts of GET /v1/stats/mine.
type MyStats struct {
	Notes, Decisions, Attempts, Handoffs int
	Takeaways, TakeawaysProposed         int
	Sessions                             int
}

// counts reports whether projectID is inside the filter.
func (f MyStatsFilter) counts(projectID string) bool {
	if slices.Contains(f.Unreadable, projectID) {
		return false
	}
	return !f.Limited || slices.Contains(f.Allowed, projectID)
}

// myStatsWindow is the session window of GET /v1/stats/mine.
const myStatsWindow = 7 * 24 * time.Hour

// myRecordCounts are the per-kind record counts of the answer.
type myRecordCounts struct {
	Notes     int `json:"notes"`
	Decisions int `json:"decisions"`
	Attempts  int `json:"attempts"`
	Handoffs  int `json:"handoffs"`
}

// myStatsResponse is the GET /v1/stats/mine answer.
type myStatsResponse struct {
	Records           myRecordCounts `json:"records"`
	Takeaways         int            `json:"takeaways"`
	TakeawaysProposed int            `json:"takeawaysProposed"`
	Sessions          int            `json:"sessions"`
	SessionsSince     time.Time      `json:"sessionsSince"`
}

// myStats serves GET /v1/stats/mine: counts of what the caller created. It
// reads only the caller's own rows, so it writes no access-audit row.
func (a *API) myStats(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFrom(r.Context())
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	filter := MyStatsFilter{
		UserID: principal.User.ID, Unreadable: view.unreadable(),
		SessionsSince: a.cfg.Now().UTC().Add(-myStatsWindow),
	}
	if grant := grantFrom(r.Context()); grant.projectLimited() {
		filter.Limited, filter.Allowed = true, slices.Clone(grant.projects)
	}
	stats, err := a.store.CountMine(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, myStatsResponse{
		Records:   myRecordCounts{Notes: stats.Notes, Decisions: stats.Decisions, Attempts: stats.Attempts, Handoffs: stats.Handoffs},
		Takeaways: stats.Takeaways, TakeawaysProposed: stats.TakeawaysProposed,
		Sessions: stats.Sessions, SessionsSince: filter.SessionsSince,
	})
}

// SchemaVersionReader is the optional store method behind the schema version
// of GET /v1/admin/status: the newest migration applied to the database. A
// store without a schema (the memory store) does not implement it.
type SchemaVersionReader interface {
	SchemaVersion(ctx context.Context) (int, error)
}

// serverStatusResponse is the GET /v1/admin/status answer.
type serverStatusResponse struct {
	Build BuildInfo `json:"build"`
	// Ready is whether the database answers, as on /ready.
	Ready bool `json:"ready"`
	// SchemaVersion is the newest migration applied to the database;
	// omitted when the store has no schema or the database does not answer.
	SchemaVersion int `json:"schemaVersion,omitempty"`
	// SupportedSchemaVersion is the newest schema this binary understands.
	SupportedSchemaVersion int `json:"supportedSchemaVersion,omitempty"`
}

// serverStatus serves GET /v1/admin/status for the console's server health
// page: the build, readiness and the database schema version. It is an
// authenticated admin route; /health, /ready and /version stay minimal.
func (a *API) serverStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	status := serverStatusResponse{Build: a.cfg.Build, SupportedSchemaVersion: a.cfg.SupportedSchemaVersion}
	if err := a.store.Ping(ctx); err != nil {
		a.logger.Warn("status readiness check failed", "request_id", requestIDFrom(r.Context()), "error", err)
		writeJSON(w, http.StatusOK, status)
		return
	}
	status.Ready = true
	if reader, ok := a.store.(SchemaVersionReader); ok {
		version, err := reader.SchemaVersion(ctx)
		if err != nil {
			a.logger.Warn("schema version read failed", "request_id", requestIDFrom(r.Context()), "error", err)
		}
		status.SchemaVersion = version
	}
	writeJSON(w, http.StatusOK, status)
}
