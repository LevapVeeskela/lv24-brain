package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The audit of reads (S4 §9). Every read path reports the private records of
// other users it is about to return (recordPrivateReads); this file turns
// those reports into access_audit rows:
//
//   - a detail read writes one row per entity;
//   - a list, search, revision page or event replay writes one row per
//     subject user and record kind, with the number of records in count
//     (entity_id only when the count is one);
//   - the record a write returns (share, review) is one row per entity with
//     action write.
//
// The audit fails closed: when a row cannot be written the private data is
// not returned (503 audit_unavailable, or the event is not sent on a stream).
// Reads of the caller's own data and of project or org data never reach it.

// Actions of an access_audit row.
type privateReadAction string

const (
	// privateReadDetail is a read of one entity by id.
	privateReadDetail privateReadAction = "read"
	// privateReadList is a list, search or revision page.
	privateReadList privateReadAction = "list"
	// privateReadStream is the event stream (replay and live events).
	privateReadStream privateReadAction = "stream"
	// privateReadWrite is the record a write returns (share, review).
	privateReadWrite privateReadAction = "write"
)

// Error codes and limits of the access audit.
const (
	accessAuditUnavailableCode = "audit_unavailable"
	accessReasonRequiredCode   = "access_reason_required"
	// AccessReasonHeader carries the reason an admin gives for reading
	// another user's private data.
	AccessReasonHeader = "X-Access-Reason"
	// AccessReasonEncodedHeader carries the same reason percent-encoded as
	// UTF-8 (JavaScript encodeURIComponent), so a browser can send any
	// language: header values are Latin-1 there. It wins over
	// AccessReasonHeader when both are present.
	AccessReasonEncodedHeader = "X-Access-Reason-Encoded"
	// maxAccessReasonRunes caps the stored reason.
	maxAccessReasonRunes = 200
	// accessAuditWriteTimeout bounds one audit insert, detached from the
	// request so a client disconnect does not drop the row.
	accessAuditWriteTimeout = 5 * time.Second
	// maxAccessAuditMemo bounds the per-stream memo of audited entities.
	maxAccessAuditMemo      = 10000
	defaultAccessAuditLimit = 50
	maximumAccessAuditLimit = 500
)

var (
	// errAccessReasonRequired: access.require_reason is on and a detail read
	// of private data carries no X-Access-Reason.
	errAccessReasonRequired = errors.New("access reason required")
	// errAccessAuditUnavailable: the audit row could not be written.
	errAccessAuditUnavailable = errors.New("access audit unavailable")
)

// AccessAuditEntry is one access_audit row.
type AccessAuditEntry struct {
	ID            int64     `json:"id"`
	At            time.Time `json:"at"`
	ActorID       string    `json:"actorId"`
	SubjectUserID string    `json:"subjectUserId"`
	EntityKind    string    `json:"entityKind"`
	EntityID      string    `json:"entityId,omitempty"`
	Action        string    `json:"action"`
	Route         string    `json:"route,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	Count         int       `json:"count"`
	// The reader's and the owner's login and display name, resolved by the
	// store when the rows are listed (one join, never stored in the row).
	// Empty when the account no longer exists; the ids stay.
	ActorLogin         string `json:"actorLogin,omitempty"`
	ActorDisplayName   string `json:"actorDisplayName,omitempty"`
	SubjectLogin       string `json:"subjectLogin,omitempty"`
	SubjectDisplayName string `json:"subjectDisplayName,omitempty"`
}

// AccessAuditFilter narrows an access-audit listing; rows come newest first.
type AccessAuditFilter struct {
	ActorID       string
	SubjectUserID string
	EntityKind    string
	Since         *time.Time
	Until         *time.Time
	Limit         int
	Offset        int
}

// AccessAuditStore persists the audit of reads (migration 0016).
type AccessAuditStore interface {
	// RecordAccessAudit inserts entries atomically: all or none.
	RecordAccessAudit(ctx context.Context, entries []AccessAuditEntry) error
	// ListAccessAudit returns rows newest first.
	ListAccessAudit(ctx context.Context, filter AccessAuditFilter) ([]AccessAuditEntry, error)
}

// recordPrivateReads is THE hook every read path calls with the private
// records of other users it is about to return (see accessaudit.go). nil
// means the reads may be returned; otherwise the caller must withhold them.
// A panicking hook is recovered, logged without content and treated as an
// unavailable audit.
func (a *API) recordPrivateReads(r *http.Request, action privateReadAction, reads []privateRead) (err error) {
	if a.privateReadHook == nil || len(reads) == 0 {
		return nil
	}
	defer func() {
		if rec := recover(); rec != nil {
			a.logger.Error("private read hook panicked",
				"request_id", requestIDFrom(r.Context()),
				"method", r.Method,
				"path", r.URL.Path,
				"panic", rec,
			)
			err = errAccessAuditUnavailable
		}
	}()
	return a.privateReadHook(r, action, reads)
}

// allowPrivateReads is recordPrivateReads for a handler that has not written
// its response yet: on refusal it writes 400 access_reason_required or 503
// audit_unavailable and returns false.
func (a *API) allowPrivateReads(w http.ResponseWriter, r *http.Request, action privateReadAction, reads []privateRead) bool {
	err := a.recordPrivateReads(r, action, reads)
	if err == nil {
		return true
	}
	writePrivateReadRefusal(w, err)
	return false
}

func writePrivateReadRefusal(w http.ResponseWriter, err error) {
	if errors.Is(err, errAccessReasonRequired) {
		writeErrorCode(w, http.StatusBadRequest, accessReasonRequiredCode,
			"reading another user's private data needs an "+AccessReasonHeader+" header")
		return
	}
	writeErrorCode(w, http.StatusServiceUnavailable, accessAuditUnavailableCode,
		"the read of another user's private data cannot be audited right now; retry later")
}

// auditPrivateReads is the production private-read hook: it applies
// access.require_reason and access.audit_admin_reads and writes the rows.
func (a *API) auditPrivateReads(r *http.Request, action privateReadAction, reads []privateRead) error {
	ctx := r.Context()
	values, err := a.settingValues(ctx)
	if err != nil {
		a.logger.Error("access audit settings read failed", "request_id", requestIDFrom(ctx), "error", err)
		return errAccessAuditUnavailable
	}
	reason := accessReason(r)
	if action == privateReadDetail && reason == "" && values.Bool(domain.SettingRequireReason) {
		return errAccessReasonRequired
	}
	if !values.Bool(domain.SettingAuditAdminReads) {
		return nil
	}
	memo := accessAuditMemoFrom(ctx)
	reads = memo.unseen(action, reads)
	if len(reads) == 0 {
		return nil
	}
	principal, _ := principalFrom(ctx)
	entries := accessAuditEntries(principal.User.ID, action, accessAuditRoute(r), reason, reads)
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accessAuditWriteTimeout)
	defer cancel()
	if err := a.store.RecordAccessAudit(writeCtx, entries); err != nil {
		a.logger.Error("access audit write failed",
			"request_id", requestIDFrom(ctx),
			"action", string(action),
			"rows", len(entries),
			"error", err,
		)
		return errAccessAuditUnavailable
	}
	memo.add(action, reads)
	return nil
}

// accessAuditEntries groups reads into rows: one per entity for a detail
// read or a write, one per subject user and kind (with count) otherwise.
// Repeated entities count once.
func accessAuditEntries(actorID string, action privateReadAction, route, reason string, reads []privateRead) []AccessAuditEntry {
	type group struct {
		subject, kind string
		ids           []string
	}
	var groups []*group
	index := map[[2]string]*group{}
	seen := map[[3]string]bool{}
	perEntity := action == privateReadDetail || action == privateReadWrite
	for _, read := range reads {
		if read.OwnerID == "" || seen[[3]string{read.OwnerID, read.Kind, read.ID}] {
			continue
		}
		seen[[3]string{read.OwnerID, read.Kind, read.ID}] = true
		key := [2]string{read.OwnerID, read.Kind}
		if perEntity {
			key[1] += "\x00" + read.ID
		}
		g, ok := index[key]
		if !ok {
			g = &group{subject: read.OwnerID, kind: read.Kind}
			index[key] = g
			groups = append(groups, g)
		}
		g.ids = append(g.ids, read.ID)
	}
	entries := make([]AccessAuditEntry, 0, len(groups))
	for _, g := range groups {
		entry := AccessAuditEntry{
			ActorID: actorID, SubjectUserID: g.subject, EntityKind: g.kind,
			Action: string(action), Route: route, Reason: reason, Count: len(g.ids),
		}
		if len(g.ids) == 1 {
			entry.EntityID = g.ids[0]
		}
		entries = append(entries, entry)
	}
	return entries
}

// accessAuditRoute is the route pattern of the request ("GET
// /v1/notes/{id}"), so the row names the route without repeating ids.
func accessAuditRoute(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return r.Method + " " + r.URL.Path
}

// errInvalidAccessReason: X-Access-Reason-Encoded is not percent-encoded
// UTF-8 text without control characters.
var errInvalidAccessReason = errors.New(AccessReasonEncodedHeader + " must be non-empty percent-encoded UTF-8 text without control characters")

// Zero-width non-joiner and joiner are format characters that real text
// needs (Persian and Indic words, emoji sequences), so a reason keeps them.
const (
	zeroWidthNonJoiner = '\u200c'
	zeroWidthJoiner    = '\u200d'
)

// unsafeReasonRune reports a character no stored reason keeps: control
// characters, format characters other than ZWNJ and ZWJ (bidi overrides and
// isolates, U+FEFF, U+2060-U+2064, tags) and the line and paragraph
// separators (U+2028, U+2029), which would break a log or a table cell.
func unsafeReasonRune(char rune) bool {
	if char == zeroWidthNonJoiner || char == zeroWidthJoiner {
		return false
	}
	return unicode.IsControl(char) || unicode.In(char, unicode.Cf, unicode.Zl, unicode.Zp)
}

// decodeAccessReason decodes X-Access-Reason-Encoded. present is false when
// the header is absent. Invalid percent-encoding, invalid UTF-8 or a control
// or format character (except ZWNJ and ZWJ), U+2028 or U+2029, or a value that decodes to empty or
// whitespace fails; a "+" stays a plus (encodeURIComponent writes a
// space as %20).
func decodeAccessReason(r *http.Request) (reason string, present bool, err error) {
	values, present := r.Header[AccessReasonEncodedHeader]
	if !present {
		return "", false, nil
	}
	if len(values) != 1 {
		return "", true, errInvalidAccessReason
	}
	decoded, err := url.PathUnescape(values[0])
	if err != nil || !utf8.ValidString(decoded) {
		return "", true, errInvalidAccessReason
	}
	if strings.TrimSpace(decoded) == "" {
		// An empty encoded reason would win over X-Access-Reason and drop it.
		return "", true, errInvalidAccessReason
	}
	for _, char := range decoded {
		if unsafeReasonRune(char) {
			return "", true, errInvalidAccessReason
		}
	}
	return decoded, true, nil
}

// rejectInvalidAccessReason answers 400 invalid_argument on any route when
// X-Access-Reason-Encoded is present but invalid, before the handler runs:
// a reason is never silently dropped. The value is not echoed or logged.
func rejectInvalidAccessReason(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, err := decodeAccessReason(r); err != nil {
			writeErrorCode(w, http.StatusBadRequest, "invalid_argument", err.Error())
			return
		}
		next.ServeHTTP(w, r)
	})
}

// accessReason is the trimmed reason without control characters, capped to
// maxAccessReasonRunes: X-Access-Reason-Encoded decoded when present (the
// router has rejected an invalid one), else X-Access-Reason. It is stored
// in the row only, never logged.
func accessReason(r *http.Request) string {
	raw := r.Header.Get(AccessReasonHeader)
	if decoded, present, err := decodeAccessReason(r); present && err == nil {
		raw = decoded
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	runes := 0
	for _, char := range raw {
		if char == utf8.RuneError || unsafeReasonRune(char) {
			continue
		}
		if runes == maxAccessReasonRunes {
			break
		}
		b.WriteRune(char)
		runes++
	}
	return strings.TrimSpace(b.String())
}

// accessAuditMemo remembers the entities a long-lived request (the event
// stream) already audited, so a record replayed and then delivered live is
// one row. Other requests have none.
type accessAuditMemo struct {
	mu   sync.Mutex
	seen map[[2]string]bool
}

type accessAuditMemoKey struct{}

// withAccessAuditMemo attaches a memo to ctx.
func withAccessAuditMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, accessAuditMemoKey{}, &accessAuditMemo{seen: map[[2]string]bool{}})
}

func accessAuditMemoFrom(ctx context.Context) *accessAuditMemo {
	memo, _ := ctx.Value(accessAuditMemoKey{}).(*accessAuditMemo)
	return memo
}

func (m *accessAuditMemo) unseen(_ privateReadAction, reads []privateRead) []privateRead {
	if m == nil {
		return reads
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(reads), func(read privateRead) bool {
		return m.seen[[2]string{read.Kind, read.ID}]
	})
}

func (m *accessAuditMemo) add(_ privateReadAction, reads []privateRead) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.seen)+len(reads) > maxAccessAuditMemo {
		m.seen = map[[2]string]bool{}
	}
	for _, read := range reads {
		m.seen[[2]string{read.Kind, read.ID}] = true
	}
}

// listOwnAccessAudit is GET /v1/access-audit/mine: who read the caller's
// private data. Reading the audit is not itself audited.
func (a *API) listOwnAccessAudit(w http.ResponseWriter, r *http.Request) {
	filter, ok := a.accessAuditFilter(w, r)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	filter.SubjectUserID = principal.User.ID
	a.writeAccessAudit(w, r, filter)
}

// listAccessAudit is GET /v1/access-audit (audit.read): every row, with the
// filters actor, subject, entityKind, since, until, limit and offset.
func (a *API) listAccessAudit(w http.ResponseWriter, r *http.Request) {
	filter, ok := a.accessAuditFilter(w, r)
	if !ok {
		return
	}
	filter.ActorID = queryString(r, "actor")
	filter.SubjectUserID = queryString(r, "subject")
	a.writeAccessAudit(w, r, filter)
}

func (a *API) accessAuditFilter(w http.ResponseWriter, r *http.Request) (AccessAuditFilter, bool) {
	filter := AccessAuditFilter{
		EntityKind: queryString(r, "entityKind"),
		Limit:      clampAccessAuditLimit(queryInt(r, "limit")),
		Offset:     max(queryInt(r, "offset"), 0),
	}
	for name, target := range map[string]**time.Time{"since": &filter.Since, "until": &filter.Until} {
		raw := strings.TrimSpace(queryString(r, name))
		if raw == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			a.writeError(w, r, domain.NewValidationError("accessAudit."+name, "must be an RFC 3339 timestamp"))
			return AccessAuditFilter{}, false
		}
		parsed = parsed.UTC()
		*target = &parsed
	}
	return filter, true
}

func (a *API) writeAccessAudit(w http.ResponseWriter, r *http.Request, filter AccessAuditFilter) {
	entries, err := a.store.ListAccessAudit(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if entries == nil {
		entries = []AccessAuditEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": entries})
}

// clampAccessAuditLimit applies the default and maximum page size.
func clampAccessAuditLimit(limit int) int {
	switch {
	case limit <= 0:
		return defaultAccessAuditLimit
	case limit > maximumAccessAuditLimit:
		return maximumAccessAuditLimit
	default:
		return limit
	}
}
