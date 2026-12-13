package httpapi

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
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
	// Retention is the retention job; omitted when the server keeps no
	// database (memory mode) or the database does not answer.
	Retention *retentionStatus `json:"retention,omitempty"`
	// Counts are bounded row counts of the main tables; omitted like
	// Retention.
	Counts *tableCounts `json:"counts,omitempty"`
}

// RetentionSchedule is this process's retention job: its interval and
// when its timer fires next (nil while a sweep runs).
type RetentionSchedule struct {
	Interval  time.Duration
	NextRunAt *time.Time
}

// RetentionRemoved counts the rows one retention run deleted, per table.
type RetentionRemoved struct {
	AuditEvents     int64 `json:"audit_events"`
	AccessAudit     int64 `json:"access_audit"`
	Revisions       int64 `json:"revisions"`
	AuthRevocations int64 `json:"auth_revocations"`
	RefreshTokens   int64 `json:"refresh_tokens"`
	APITokens       int64 `json:"api_tokens"`
}

// RetentionRun is the last finished retention run of any replica.
type RetentionRun struct {
	StartedAt  time.Time        `json:"startedAt"`
	FinishedAt time.Time        `json:"finishedAt"`
	Outcome    string           `json:"outcome"`
	Removed    RetentionRemoved `json:"removed"`
	Error      string           `json:"error,omitempty"`
}

// TableCount is the bounded row count of one table: AtLeast means the
// table holds more than Rows (counting stopped at the cap). Unknown means
// this table's count failed or timed out and no earlier count exists; Rows
// is then 0. Stale means the latest pass could not count it and Rows and
// AtLeast are an earlier pass's, AgeSeconds old.
type TableCount struct {
	Table   string `json:"table"`
	Rows    int64  `json:"rows"`
	AtLeast bool   `json:"atLeast"`
	Unknown bool   `json:"unknown,omitempty"`
	Stale   bool   `json:"stale,omitempty"`
	// AgeSeconds is set only with Stale: how old Rows is.
	AgeSeconds *int64 `json:"ageSeconds,omitempty"`
}

// AdminStatusReader is the optional store side of GET /v1/admin/status
// retention and counts; a store without a database (the memory store) does
// not implement it.
type AdminStatusReader interface {
	// LastRetentionRun is nil when no run was recorded.
	LastRetentionRun(ctx context.Context) (*RetentionRun, error)
	// CountStatusTables counts each table up to limit rows; a table whose
	// count fails is Unknown, an error means no count could start.
	CountStatusTables(ctx context.Context, limit int64) ([]TableCount, error)
}

// retentionStatus is the retention part of GET /v1/admin/status.
type retentionStatus struct {
	// Enabled is whether this process schedules retention runs.
	Enabled bool `json:"enabled"`
	// IntervalSeconds is the time between this process's runs (0 when
	// disabled).
	IntervalSeconds int64 `json:"intervalSeconds"`
	// NextRunAt is when this process runs next; omitted when disabled or
	// while a run is in progress. Other replicas keep their own timers.
	NextRunAt *time.Time `json:"nextRunAt,omitempty"`
	// LastRun is the last finished run of any replica; omitted when none
	// was recorded (schema 23 and later).
	LastRun *RetentionRun `json:"lastRun,omitempty"`
}

// tableCounts is the counts part of GET /v1/admin/status.
type tableCounts struct {
	// Limit is the cap of every count.
	Limit int64 `json:"limit"`
	// CountedAt is when this process counted; AgeSeconds is how old the
	// counts are (they are cached for statusCountsTTL).
	CountedAt  time.Time    `json:"countedAt"`
	AgeSeconds int64        `json:"ageSeconds"`
	Tables     []TableCount `json:"tables"`
}

const (
	// statusCountLimit caps each table count of GET /v1/admin/status, so
	// a count costs at most this many row reads per table.
	statusCountLimit = 100000
	// statusCountsTTL is how long one process reuses its counts, so page
	// loads do not rescan the tables.
	statusCountsTTL = 20 * time.Second
	// statusCountsBudget bounds one counting pass; tables it leaves out
	// are Unknown.
	statusCountsBudget = 3 * time.Second
)

// statusCountsCache holds this process's last table counts. Its mutex is
// held while counting, so concurrent page loads count once.
//
// countedAt is the latest pass that counted at least one table; passedAt is
// the latest pass at all, also one that counted none. A table counted
// before passedAt is stale.
type statusCountsCache struct {
	mu        sync.Mutex
	countedAt time.Time
	passedAt  time.Time
	tables    []cachedTableCount
}

// cachedTableCount is one table's count and when it was counted: earlier
// than the cache's countedAt when the latest pass could not count it.
type cachedTableCount struct {
	count     TableCount
	countedAt time.Time
}

// anyCounted reports whether a pass counted at least one table.
func anyCounted(tables []TableCount) bool {
	for _, count := range tables {
		if !count.Unknown {
			return true
		}
	}
	return false
}

// mergeTableCounts takes the counts of a pass and, for each table the pass
// left unknown, the previous pass's value with its own time.
func mergeTableCounts(previous []cachedTableCount, tables []TableCount, now time.Time) []cachedTableCount {
	earlier := make(map[string]cachedTableCount, len(previous))
	for _, entry := range previous {
		if !entry.count.Unknown {
			earlier[entry.count.Table] = entry
		}
	}
	merged := make([]cachedTableCount, 0, len(tables))
	for _, count := range tables {
		if entry, ok := earlier[count.Table]; ok && count.Unknown {
			merged = append(merged, entry)
			continue
		}
		merged = append(merged, cachedTableCount{count: count, countedAt: now})
	}
	return merged
}

// answer renders the cache at now: a table counted before the latest pass
// is Stale with its own age.
func (c *statusCountsCache) answer(now time.Time) *tableCounts {
	tables := make([]TableCount, 0, len(c.tables))
	for _, entry := range c.tables {
		count := entry.count
		count.Stale, count.AgeSeconds = false, nil
		if entry.countedAt.Before(c.passedAt) {
			age := int64(now.Sub(entry.countedAt) / time.Second)
			count.Stale, count.AgeSeconds = true, &age
		}
		tables = append(tables, count)
	}
	return &tableCounts{
		Limit: statusCountLimit, CountedAt: c.countedAt.UTC(),
		AgeSeconds: int64(now.Sub(c.countedAt) / time.Second), Tables: tables,
	}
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
	if reader, ok := a.store.(AdminStatusReader); ok {
		status.Retention, status.Counts = a.adminStatusDetail(ctx, r, reader)
	}
	writeJSON(w, http.StatusOK, status)
}

// adminStatusDetail reads the retention job and the bounded counts. A
// failed read is logged and leaves its part out, as the schema version.
func (a *API) adminStatusDetail(ctx context.Context, r *http.Request, reader AdminStatusReader) (*retentionStatus, *tableCounts) {
	retention := &retentionStatus{}
	if a.cfg.RetentionSchedule != nil {
		if schedule := a.cfg.RetentionSchedule(); schedule != nil {
			retention.Enabled = true
			retention.IntervalSeconds = int64(schedule.Interval / time.Second)
			retention.NextRunAt = schedule.NextRunAt
		}
	}
	last, err := reader.LastRetentionRun(ctx)
	if err != nil {
		a.logger.Warn("retention status read failed", "request_id", requestIDFrom(r.Context()), "error", err)
		retention = nil
	} else {
		retention.LastRun = last
	}
	return retention, a.statusCounts(r, reader)
}

// statusCounts answers the cached counts, counting again once they are
// statusCountsTTL old. The count runs detached from the caller (a client
// that goes away does not cut it), within statusCountsBudget. A failed
// count keeps the previous counts (their age says how old) or, before the
// first one, leaves the counts out; a table one pass cannot count keeps its
// previous value, marked stale.
func (a *API) statusCounts(r *http.Request, reader AdminStatusReader) *tableCounts {
	cache := &a.countsCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	now := a.cfg.Now()
	if cache.tables == nil || now.Sub(cache.passedAt) >= statusCountsTTL || now.Before(cache.passedAt) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), statusCountsBudget)
		tables, err := reader.CountStatusTables(ctx, statusCountLimit)
		cancel()
		switch {
		case err != nil:
			a.logger.Warn("status counts read failed", "request_id", requestIDFrom(r.Context()), "error", err)
		case !anyCounted(tables):
			// A pass that counted nothing failed: countedAt keeps the last
			// pass that counted, and every kept value is marked stale.
			a.logger.Warn("status counts read counted no table", "request_id", requestIDFrom(r.Context()))
			if cache.tables != nil {
				cache.tables, cache.passedAt = mergeTableCounts(cache.tables, tables, now), now
			}
		default:
			cache.tables, cache.countedAt, cache.passedAt = mergeTableCounts(cache.tables, tables, now), now, now
		}
	}
	if cache.tables == nil {
		return nil
	}
	return cache.answer(now)
}

// privateReadKindUserStats is the access-audit kind of an admin's read of
// another user's counts.
const privateReadKindUserStats = "user_stats"

// userStatsResponse is the GET /v1/users/{id}/stats answer: the counts of
// GET /v1/stats/mine for that user plus their enrolled machines.
type userStatsResponse struct {
	myStatsResponse
	// Machines counts the user's active (not revoked) enrolled machines.
	Machines int `json:"machines"`
}

// userStats serves GET /v1/users/{id}/stats for the console's user detail
// page (users.manage). The counts include the user's private records, so
// for another user it is a private read (S4 §9): it needs the capability to
// read other users' private data, honours access.require_reason and writes
// one access-audit row (kind user_stats, the user's id) before it answers.
// The caller's own stats write no row.
func (a *API) userStats(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFrom(r.Context())
	// The order is capability (403), then the user (404), then the
	// private-read gate (reason, audit row), and only then the counts.
	other := r.PathValue("id") != principal.User.ID
	if other && !requireCapability(w, r, domain.CapReadOthersPrivate, "the counts of another user need an admin") {
		return
	}
	target, err := a.store.GetUser(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if other && !a.allowPrivateReads(w, r, privateReadDetail, []privateRead{{Kind: privateReadKindUserStats, ID: target.ID, OwnerID: target.ID}}) {
		return
	}
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	filter := MyStatsFilter{
		UserID: target.ID, Unreadable: view.unreadable(),
		SessionsSince: a.cfg.Now().UTC().Add(-myStatsWindow),
	}
	grant := grantFrom(r.Context())
	if grant.projectLimited() {
		filter.Limited, filter.Allowed = true, slices.Clone(grant.projects)
	}
	stats, err := a.store.CountMine(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// As in GET /v1/stats/mine, a project-limited token counts only what
	// lies in its projects; a machine lies in none, so it counts 0.
	machines := 0
	if !grant.projectLimited() {
		if machines, err = a.activeMachineCount(r, target.ID); err != nil {
			a.writeError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, userStatsResponse{
		myStatsResponse: myStatsResponse{
			Records:   myRecordCounts{Notes: stats.Notes, Decisions: stats.Decisions, Attempts: stats.Attempts, Handoffs: stats.Handoffs},
			Takeaways: stats.Takeaways, TakeawaysProposed: stats.TakeawaysProposed,
			Sessions: stats.Sessions, SessionsSince: filter.SessionsSince,
		},
		Machines: machines,
	})
}

// activeMachineCount counts the active machines of userID, page by page.
func (a *API) activeMachineCount(r *http.Request, userID string) (int, error) {
	const pageSize = 500
	count := 0
	for offset := 0; ; offset += pageSize {
		machines, err := a.store.ListMachines(r.Context(), MachineFilter{UserID: userID, Limit: pageSize, Offset: offset})
		if err != nil {
			return 0, err
		}
		for _, machine := range machines {
			if machine.Status == domain.MachineActive {
				count++
			}
		}
		if len(machines) < pageSize {
			return count, nil
		}
	}
}
