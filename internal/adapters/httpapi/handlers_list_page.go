package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// maxDirectoryPageLimit caps limit on GET /v1/users and GET /v1/projects.
const maxDirectoryPageLimit = 500

// directoryPage is the paging of GET /v1/users and GET /v1/projects. These
// lists predate paging, so without limit the answer stays the whole
// (filtered) list, as older clients expect; offset alone skips rows.
type directoryPage struct {
	limit  int // 0: no limit
	offset int
}

// parseDirectoryPage reads limit and offset: integers, limit at least 1
// (values over maxDirectoryPageLimit are capped), offset at least 0.
func parseDirectoryPage(r *http.Request) (directoryPage, error) {
	var page directoryPage
	query := r.URL.Query()
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			return directoryPage{}, domain.NewValidationError("limit", "must be a positive integer")
		}
		page.limit = min(limit, maxDirectoryPageLimit)
	}
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil || offset < 0 {
			return directoryPage{}, domain.NewValidationError("offset", "must be a non-negative integer")
		}
		page.offset = offset
	}
	return page, nil
}

// directoryPageOf returns the rows of items the page selects.
func directoryPageOf[T any](items []T, page directoryPage) []T {
	if page.offset >= len(items) {
		return []T{}
	}
	items = items[page.offset:]
	if page.limit > 0 && page.limit < len(items) {
		items = items[:page.limit]
	}
	return items
}

// containsFold reports whether s contains the (already lower-cased) needle,
// ignoring case.
func containsFold(s, needle string) bool {
	return strings.Contains(strings.ToLower(s), needle)
}

// pagedList is the answer of a directory list: the rows of the page and
// total, the number of rows matching the filters before paging.
type pagedList[T any] struct {
	Items []T `json:"items"`
	Total int `json:"total"`
}

// userListFilter is the filter of GET /v1/users.
type userListFilter struct {
	q     string // lower-cased substring of login or display name
	role  domain.Role
	state string // "", "enabled" or "disabled"
}

func parseUserListFilter(r *http.Request) (userListFilter, error) {
	filter := userListFilter{q: strings.ToLower(queryString(r, "q"))}
	if raw := queryString(r, "role"); raw != "" {
		filter.role = domain.Role(raw)
		if !filter.role.Valid() {
			return userListFilter{}, domain.NewValidationError("role", "unknown role")
		}
	}
	switch state := queryString(r, "state"); state {
	case "", "enabled", "disabled":
		filter.state = state
	default:
		return userListFilter{}, domain.NewValidationError("state", "must be enabled or disabled")
	}
	return filter, nil
}

func (f userListFilter) match(user UserRecord) bool {
	if f.q != "" && !containsFold(user.Login, f.q) && !containsFold(user.DisplayName, f.q) {
		return false
	}
	if f.role != "" && user.Role != f.role {
		return false
	}
	switch f.state {
	case "enabled":
		return !user.Disabled()
	case "disabled":
		return user.Disabled()
	}
	return true
}

// parseProjectAccessFilter reads ?access=restricted|open of GET /v1/projects;
// absent or empty keeps both.
func parseProjectAccessFilter(r *http.Request) (restricted, open bool, err error) {
	switch value := strings.TrimSpace(r.URL.Query().Get("access")); value {
	case "":
		return false, false, nil
	case "restricted":
		return true, false, nil
	case "open":
		return false, true, nil
	default:
		return false, false, domain.NewValidationError("access", "must be restricted or open")
	}
}
