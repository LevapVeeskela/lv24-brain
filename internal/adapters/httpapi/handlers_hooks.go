package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// GET /v1/hooks/health (S4 §10): per enrolled machine, when its capture
// hooks last reported, so an operator sees whose capture is broken. The
// last event time is the newest updated_at of the machine's work sessions
// (every uploaded event batch moves it); a machine is stale when it is
// active and reported nothing within staleAfter. Clients report no hook
// errors to the server yet, so the answer has no last-error field.
//
// A member sees its own machines. A caller with users.manage (an admin) sees
// every machine, or one user's with ?userId=; reading another user's machine
// health writes an access-audit row (kind hook_health, one per subject user)
// and fails closed like every audited read.

const (
	// hookHealthLookback bounds the sessions read: a session not updated
	// within it no longer counts for the last event.
	hookHealthLookback = 30 * 24 * time.Hour
	// hookHealthDefaultStale is the default staleAfter.
	hookHealthDefaultStale = 24 * time.Hour
	// privateReadKindHookHealth is the access-audit kind of an admin's read
	// of another user's machine health.
	privateReadKindHookHealth = "hook_health"
)

// hookHealthMaxSessions bounds the sessions one request reads (rounded up to
// a page); past it the answer is truncated. A variable only so tests can
// lower it.
var hookHealthMaxSessions = 20000

// HookHealth is the capture health of one enrolled machine.
type HookHealth struct {
	MachineID     string               `json:"machineId"`
	UserID        string               `json:"userId"`
	Name          string               `json:"name"`
	Status        domain.MachineStatus `json:"status"`
	EngineVersion string               `json:"engineVersion,omitempty"`
	LastSeen      time.Time            `json:"lastSeen"`
	// LastEventAt is the newest session update of the machine; absent when
	// it reported nothing within the lookback.
	LastEventAt time.Time `json:"lastEventAt,omitzero"`
	// Stale: an active machine without a report within staleAfter.
	Stale     bool                `json:"stale"`
	Harnesses []HookHarnessHealth `json:"harnesses"`
}

// HookHarnessHealth is the capture health of one harness on a machine.
type HookHarnessHealth struct {
	Harness     string    `json:"harness"`
	LastEventAt time.Time `json:"lastEventAt"`
	Sessions    int       `json:"sessions"`
}

// hookHealth serves GET /v1/hooks/health.
func (a *API) hookHealth(w http.ResponseWriter, r *http.Request) {
	staleAfter, err := hookStaleAfter(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	principal, _ := principalFrom(r.Context())
	userID := principal.User.ID
	if callerCan(r.Context(), domain.CapManageUsers) {
		// userId=me reads only the caller's machines: no other user's
		// rows, so no access reason and no access-audit row.
		userID = userQuery(r, "userId", principal.User.ID)
	}
	machines, err := a.hookMachines(r, userID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	sessions, truncated, err := a.hookSessions(r, userID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	now := a.cfg.Now().UTC()
	items := hookHealthItems(machines, sessions, now, staleAfter)
	var reads []privateRead
	for _, item := range items {
		if item.UserID != principal.User.ID {
			reads = append(reads, privateRead{Kind: privateReadKindHookHealth, ID: item.MachineID, OwnerID: item.UserID})
		}
	}
	if len(reads) > 0 && !a.requireAccessReason(w, r) {
		return
	}
	if !a.allowPrivateReads(w, r, privateReadList, reads) {
		return
	}
	// limitedToProjects: a project-limited token counts only the sessions of
	// its projects, so a machine may look stale while it reports elsewhere.
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "staleAfter": staleAfter.String(), "generatedAt": now,
		"truncated": truncated, "limitedToProjects": grantFrom(r.Context()).projectLimited(),
	})
}

func hookStaleAfter(r *http.Request) (time.Duration, error) {
	raw := queryString(r, "staleAfter")
	if raw == "" {
		return hookHealthDefaultStale, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < time.Minute || value > hookHealthLookback {
		return 0, domain.NewValidationError("staleAfter", "must be a duration between 1m and 720h")
	}
	return value, nil
}

// hookMachines lists the machines of userID ("" lists every user's).
func (a *API) hookMachines(r *http.Request, userID string) ([]domain.EnrolledMachine, error) {
	var out []domain.EnrolledMachine
	err := pageAll(func(offset int) (int, error) {
		items, err := a.store.ListMachines(r.Context(), MachineFilter{UserID: userID, Limit: graphPageSize, Offset: offset})
		out = append(out, items...)
		return len(items), err
	})
	return out, err
}

// hookSessions lists the sessions of userID ("" every user's) updated within
// the lookback, through the reader of the request and the token's project
// allow-list. truncated reports that hookHealthMaxSessions stopped the read.
func (a *API) hookSessions(r *http.Request, userID string) ([]ports.WorkSession, bool, error) {
	filter := ports.WorkSessionFilter{UserID: userID, UpdatedSince: a.cfg.Now().Add(-hookHealthLookback), Limit: graphPageSize}
	if grant := grantFrom(r.Context()); grant.projectLimited() {
		filter.AllowedProjects = slices.Clone(grant.projects)
	}
	var out []ports.WorkSession
	truncated := false
	err := pageAll(func(offset int) (int, error) {
		if offset >= hookHealthMaxSessions {
			truncated = true
			return 0, nil
		}
		filter.Offset = offset
		items, err := a.store.ListWorkSessions(r.Context(), filter)
		if err == nil && offset+len(items) > hookHealthMaxSessions {
			// More sessions than the cap: keep the cap and stop.
			out = append(out, items[:hookHealthMaxSessions-offset]...)
			truncated = true
			return 0, nil
		}
		out = append(out, items...)
		return len(items), err
	})
	return out, truncated, err
}

// hookHealthItems joins machines and sessions, sorted by user then name.
func hookHealthItems(machines []domain.EnrolledMachine, sessions []ports.WorkSession, now time.Time, staleAfter time.Duration) []HookHealth {
	harnesses := map[string]map[string]*HookHarnessHealth{}
	for _, session := range sessions {
		if session.MachineID == "" {
			continue
		}
		byHarness := harnesses[session.MachineID]
		if byHarness == nil {
			byHarness = map[string]*HookHarnessHealth{}
			harnesses[session.MachineID] = byHarness
		}
		entry := byHarness[session.Harness]
		if entry == nil {
			entry = &HookHarnessHealth{Harness: session.Harness}
			byHarness[session.Harness] = entry
		}
		entry.Sessions++
		if last := latest(session.UpdatedAt, session.StartedAt).UTC(); last.After(entry.LastEventAt) {
			entry.LastEventAt = last
		}
	}
	items := make([]HookHealth, 0, len(machines))
	for _, machine := range machines {
		item := HookHealth{
			MachineID: machine.ID, UserID: machine.UserID, Name: machine.Name, Status: machine.Status,
			EngineVersion: machine.EngineVersion, LastSeen: machine.LastSeen.UTC(), Harnesses: []HookHarnessHealth{},
		}
		for _, entry := range harnesses[machine.ID] {
			item.Harnesses = append(item.Harnesses, *entry)
			if entry.LastEventAt.After(item.LastEventAt) {
				item.LastEventAt = entry.LastEventAt
			}
		}
		slices.SortFunc(item.Harnesses, func(x, y HookHarnessHealth) int { return strings.Compare(x.Harness, y.Harness) })
		item.Stale = machine.Status == domain.MachineActive && (item.LastEventAt.IsZero() || now.Sub(item.LastEventAt) > staleAfter)
		items = append(items, item)
	}
	slices.SortFunc(items, func(x, y HookHealth) int {
		if c := strings.Compare(x.UserID, y.UserID); c != 0 {
			return c
		}
		if c := strings.Compare(x.Name, y.Name); c != 0 {
			return c
		}
		return strings.Compare(x.MachineID, y.MachineID)
	})
	return items
}
