package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The audit CSV (0.34): GET /v1/audit/csv?link= streams the events of the
// GET /v1/audit filters as the file the console's audit page builds
// (web/console/src/pages/admin/audit: lib/csv.ts and auditCsv in
// model/AuditStore.ts), so both produce the same bytes: a UTF-8 byte-order
// mark, CRLF line ends, every cell quoted, a cell a spreadsheet would read
// as a formula prefixed with an apostrophe, the columns id, createdAt,
// actor, action, entityKind, entityId, revision, detail, newest first, at
// most auditCSVRowCap events. Past the cap the server adds one marker row
// (the console shows that in its page instead) and the header
// X-Brain-Truncated: true. The export writes one audit.csv_exported row
// before the first byte; when that row cannot be written the answer is 503
// audit_unavailable and no file is served.

const (
	// AuditCSVExported is the audit action of one audit CSV download.
	AuditCSVExported = "audit.csv_exported"
	// auditCSVRowCap is the console's AUDIT_EXPORT_LIMIT.
	auditCSVRowCap = 5000
)

// auditCSVHeader is the console's AUDIT_CSV_HEADER.
var auditCSVHeader = []string{"id", "createdAt", "actor", "action", "entityKind", "entityId", "revision", "detail"}

// createAuditCSVLink serves POST /v1/audit/csv-link: the filters of GET
// /v1/audit (limit and offset are ignored), checked now, and a link to GET
// /v1/audit/csv.
func (a *API) createAuditCSVLink(w http.ResponseWriter, r *http.Request) {
	if _, err := auditFilterFromQuery(r); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.mintLink(w, r, auditCSVLinkPrefix, auditCSVLinkTarget, "/v1/audit/csv")
}

// auditCSV serves GET /v1/audit/csv, replayed from its link.
func (a *API) auditCSV(w http.ResponseWriter, r *http.Request) {
	filter, err := auditFilterFromQuery(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	events, truncated, err := a.auditCSVEvents(r, filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// Fail closed, like the other audited reads: no row, no file.
	if err := a.recordAudit(r, "", SecurityEvent{
		Action: AuditCSVExported, EntityKind: "audit", EntityID: "csv",
		Detail: map[string]any{
			"rows": len(events), "truncated": truncated,
			"actor": filter.Actor, "action": filter.Action, "entityKind": filter.EntityKind, "entityId": filter.EntityID,
		},
	}); err != nil {
		writeErrorCode(w, http.StatusServiceUnavailable, accessAuditUnavailableCode,
			"the audit export cannot be audited right now; retry later")
		return
	}
	now := a.cfg.Now().UTC()
	header := w.Header()
	header.Set("Content-Type", "text/csv; charset=utf-8")
	header.Set("Content-Disposition", `attachment; filename="brain-audit-`+now.Format("20060102-1504")+`.csv"`)
	header.Set("Cache-Control", "no-store")
	if truncated {
		header.Set("X-Brain-Truncated", "true")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(auditCSVDocument(events, truncated)))
}

// auditCSVEvents reads the matching events page by page, newest first, up
// to the cap, de-duplicated by id as the console does; truncated reports
// that an event beyond the cap exists.
func (a *API) auditCSVEvents(r *http.Request, filter AuditFilter) ([]AuditEvent, bool, error) {
	seen := map[int64]bool{}
	var out []AuditEvent
	offset := 0
	for {
		filter.Limit, filter.Offset = min(maximumAuditListLimit, auditCSVRowCap-offset), offset
		page, err := a.store.ListAuditEvents(r.Context(), filter)
		if err != nil {
			return nil, false, err
		}
		for _, event := range page {
			if !seen[event.ID] {
				seen[event.ID] = true
				out = append(out, event)
			}
		}
		offset += len(page)
		if len(page) < filter.Limit || offset >= auditCSVRowCap {
			break
		}
	}
	if offset < auditCSVRowCap {
		return out, false, nil
	}
	filter.Limit, filter.Offset = 1, offset
	more, err := a.store.ListAuditEvents(r.Context(), filter)
	return out, len(more) > 0, err
}

// auditCSVDocument is the console's auditCsv, plus the marker row when
// truncated.
func auditCSVDocument(events []AuditEvent, truncated bool) string {
	var b strings.Builder
	b.WriteString("\uFEFF")
	writeCSVLine(&b, auditCSVHeader)
	for _, event := range events {
		created := event.CreatedAt.Format(time.RFC3339Nano)
		if strings.HasPrefix(created, "0001-") {
			created = ""
		}
		revision := ""
		if event.Revision != 0 {
			revision = strconv.FormatInt(event.Revision, 10)
		}
		writeCSVLine(&b, []string{
			strconv.FormatInt(event.ID, 10), created, event.Actor, event.Action, event.EntityKind, event.EntityID,
			revision, auditCSVDetail(event.Detail),
		})
	}
	if truncated {
		marker := fmt.Sprintf("# truncated: more than %d events match; narrow the filters for the rest", auditCSVRowCap)
		writeCSVLine(&b, []string{marker, "", "", "", "", "", "", ""})
	}
	return b.String()
}

func writeCSVLine(b *strings.Builder, cells []string) {
	for i, cell := range cells {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(csvCell(cell))
	}
	b.WriteString("\r\n")
}

// csvCell is the console's csvCell: quoted, quotes doubled, and an
// apostrophe before a cell that starts with a tab or carriage return, or
// with = + - @ (or their full-width forms) after any leading white space,
// no-break or zero-width spaces.
func csvCell(value string) string {
	if csvNeedsFormulaGuard(value) {
		value = "'" + value
	}
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func csvNeedsFormulaGuard(value string) bool {
	if strings.HasPrefix(value, "\t") || strings.HasPrefix(value, "\r") {
		return true
	}
	rest := strings.TrimLeftFunc(value, func(c rune) bool {
		return jsWhiteSpace(c) || (c >= '\u200B' && c <= '\u200D') || c == '\u2060'
	})
	first, _ := utf8.DecodeRuneInString(rest)
	switch first {
	case '=', '+', '-', '@', '\uFF1D', '\uFF0B', '\uFF0D', '\uFF20':
		return true
	}
	return false
}

// jsWhiteSpace is the \s class of a JavaScript regular expression with the
// u flag: WhiteSpace and LineTerminator.
func jsWhiteSpace(c rune) bool {
	switch c {
	case '\t', '\n', '\v', '\f', '\r', ' ', '\u00A0', '\u1680', '\u2028', '\u2029', '\u202F', '\u205F', '\u3000', '\uFEFF':
		return true
	}
	return c >= '\u2000' && c <= '\u200A'
}

// auditCSVDetail is the console's detail cell: empty without detail, else
// a JSON object of every key (sorted as String.localeCompare sorts ASCII
// keys) and its value as text: a string as is, anything else as
// JSON.stringify writes it.
func auditCSVDetail(detail map[string]any) string {
	if len(detail) == 0 {
		return ""
	}
	keys := make([]string, 0, len(detail))
	for key := range detail {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, localeCompare)
	texts := make(map[string]any, len(detail))
	for key, value := range detail {
		if text, ok := value.(string); ok {
			texts[key] = text
			continue
		}
		texts[key] = jsStringify(normalizeJSON(value))
	}
	var b strings.Builder
	writeJSObject(&b, keys, texts)
	return b.String()
}

// normalizeJSON is value after a JSON round trip, as the console received
// it: maps of any, slices of any, float64, string, bool or nil.
func normalizeJSON(value any) any {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var out any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

// jsStringify is JSON.stringify of a value parsed from the server's JSON:
// object keys in the order the server wrote them (sorted by bytes) except
// that integer-like keys come first, as JavaScript orders own properties.
func jsStringify(value any) string {
	var b strings.Builder
	writeJSValue(&b, value)
	return b.String()
}

func writeJSValue(b *strings.Builder, value any) {
	switch v := value.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case float64:
		raw, _ := json.Marshal(v) // ES number formatting
		b.Write(raw)
	case string:
		writeJSString(b, v)
	case []any:
		b.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSValue(b, item)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		writeJSObject(b, keys, v)
	default:
		b.WriteString("null")
	}
}

// writeJSObject writes the object with keys in insertion order, except
// that JavaScript lists integer-like keys first, in numeric order.
func writeJSObject(b *strings.Builder, keys []string, values map[string]any) {
	ordered := make([]string, 0, len(keys))
	var indexes []string
	for _, key := range keys {
		if jsArrayIndex(key) {
			indexes = append(indexes, key)
		} else {
			ordered = append(ordered, key)
		}
	}
	slices.SortFunc(indexes, func(x, y string) int {
		return cmpInt(len(x), len(y), strings.Compare(x, y))
	})
	b.WriteByte('{')
	for i, key := range append(indexes, ordered...) {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSString(b, key)
		b.WriteByte(':')
		writeJSValue(b, values[key])
	}
	b.WriteByte('}')
}

func cmpInt(x, y, tie int) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return tie
}

// jsArrayIndex reports a canonical integer below 2^32 - 1, a key
// JavaScript orders before the others.
func jsArrayIndex(key string) bool {
	if key == "" || (len(key) > 1 && key[0] == '0') {
		return false
	}
	n, err := strconv.ParseUint(key, 10, 32)
	return err == nil && n < 1<<32-1
}

// writeJSString is JSON.stringify of a string: quotes and backslashes
// escaped, \b \f \n \r \t short, other controls as \u00xx; nothing else is
// escaped (unlike encoding/json, which escapes <, >, & and U+2028/2029).
func writeJSString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, c := range s {
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if c < 0x20 {
				fmt.Fprintf(b, `\u%04x`, c)
				continue
			}
			b.WriteRune(c)
		}
	}
	b.WriteByte('"')
}

// localeCompare orders keys as String.prototype.localeCompare (the root
// collation) orders ASCII keys: white space and punctuation before digits
// before letters, letters case-insensitively first, then lower case before
// upper case; punctuation among itself and non-ASCII runes by code point.
func localeCompare(x, y string) int {
	if c := compareCollation(x, y, false); c != 0 {
		return c
	}
	if c := compareCollation(x, y, true); c != 0 {
		return c
	}
	return strings.Compare(x, y)
}

func compareCollation(x, y string, tertiary bool) int {
	xs, ys := []rune(x), []rune(y)
	for i := 0; i < len(xs) && i < len(ys); i++ {
		if c := cmpInt(collationKey(xs[i], tertiary), collationKey(ys[i], tertiary), 0); c != 0 {
			return c
		}
	}
	return cmpInt(len(xs), len(ys), 0)
}

// collationKey is the weight of one rune: the primary weight (class, then
// the lower-cased rune) or, with tertiary, lower case before upper case.
func collationKey(c rune, tertiary bool) int {
	if tertiary {
		if unicode.IsUpper(c) {
			return 1
		}
		return 0
	}
	var class int
	switch {
	case c > unicode.MaxASCII:
		class = 3
	case unicode.IsLetter(c):
		class = 2
	case unicode.IsDigit(c):
		class = 1
	}
	return class<<21 | int(unicode.ToLower(c))
}
