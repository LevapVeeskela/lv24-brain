package exchange

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// ScrubbedSlug replaces the slug of a record id in a scrubbed bundle.
const ScrubbedSlug = "scrubbed"

// legacyDigestLength is how many hex digits of SHA-256 name a remapped
// legacy id (64 bits: unique for any realistic bundle).
const legacyDigestLength = 16

var (
	// recordIDShape is "<kind>-<YYYY-MM-DD>-<slug>-<ULID>" (domain.NewRecordID).
	recordIDShape = regexp.MustCompile(`^([a-z][a-z0-9]*)-([0-9]{4}-[0-9]{2}-[0-9]{2})-([a-z0-9-]+)-([0-9a-hjkmnp-tv-z]{26})$`)
	// recordIDInText finds the same shape inside free text.
	recordIDInText = regexp.MustCompile(`[a-z][a-z0-9]*-[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9-]+?-[0-9a-hjkmnp-tv-z]{26}`)
	// remappedLegacyShape is the result of the legacy rule; it is not
	// remapped again, so a scrubbed bundle scrubs to itself.
	remappedLegacyShape = regexp.MustCompile(`^[a-z]+-` + ScrubbedSlug + `-[0-9a-f]{16}$`)
)

// recordKinds are the id prefixes the legacy rule keeps; any other prefix
// becomes "record".
var recordKinds = map[string]bool{
	"note": true, "decision": true, "attempt": true, "handoff": true, "idea": true,
	"memo": true, "takeaway": true, "session": true, "state": true,
}

// idRemapper replaces record ids under --scrub, because their slug repeats
// the title (transliterated). The rule is a pure function of the old id, so
// every occurrence in the bundle (the record's own id, relation targets,
// supersedes chains, merge info, memo links, ids quoted in text) maps the
// same way, and references to records outside the bundle are remapped by the
// same rule:
//
//   - "<kind>-<date>-<slug>-<ULID>" keeps kind, date and ULID and gets the
//     slug "scrubbed", so domain.IsRecordID still holds and ids stay unique;
//   - a session id (hash based, no title) stays;
//   - any other (legacy) id becomes "<kind>-scrubbed-<first 16 hex digits of
//     SHA-256 of the old id>", with "record" for an unknown prefix.
type idRemapper struct {
	legacy  *regexp.Regexp
	changed map[string]bool
}

// newIDRemapper prepares the in-text search for the legacy ids of the bundle
// (new-shape ids are found by their shape).
func newIDRemapper(records []RecordEntry) *idRemapper {
	var legacy []string
	for _, re := range records {
		if re.Kind == "state" || re.ID == "" || recordIDShape.MatchString(re.ID) || domain.IsSessionID(re.ID) {
			continue
		}
		legacy = append(legacy, regexp.QuoteMeta(re.ID))
	}
	r := &idRemapper{changed: map[string]bool{}}
	if len(legacy) > 0 {
		sort.Slice(legacy, func(i, j int) bool { return len(legacy[i]) > len(legacy[j]) })
		r.legacy = regexp.MustCompile(`(?:` + strings.Join(legacy, "|") + `)`)
	}
	return r
}

// remap returns the scrubbed form of one record id.
func (r *idRemapper) remap(id string) string {
	if id == "" || domain.IsSessionID(id) || remappedLegacyShape.MatchString(id) {
		return id
	}
	var out string
	if m := recordIDShape.FindStringSubmatch(id); m != nil {
		out = m[1] + "-" + m[2] + "-" + ScrubbedSlug + "-" + m[4]
	} else {
		sum := sha256.Sum256([]byte(id))
		out = legacyPrefix(id) + "-" + ScrubbedSlug + "-" + hex.EncodeToString(sum[:])[:legacyDigestLength]
	}
	if out != id {
		r.changed[id] = true
	}
	return out
}

func (r *idRemapper) remapAll(ids []string) []string {
	if ids == nil {
		return nil
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = r.remap(id)
	}
	return out
}

// ref remaps a value that may name a record (an idea source id) and scrubs it
// as text otherwise.
func (r *idRemapper) ref(ex *scrub.Example, field, value string) string {
	if recordIDShape.MatchString(value) || r.isLegacyBundleID(value) {
		return r.remap(value)
	}
	return ex.String(field, value)
}

func (r *idRemapper) isLegacyBundleID(value string) bool {
	if r.legacy == nil || value == "" {
		return false
	}
	loc := r.legacy.FindStringIndex(value)
	return loc != nil && loc[0] == 0 && loc[1] == len(value)
}

// text remaps the record ids quoted inside free text: every new-shape id and
// every legacy id of the bundle, as whole tokens.
func (r *idRemapper) text(value string) string {
	if value == "" {
		return value
	}
	value = replaceTokens(value, recordIDInText, r.remap)
	if r.legacy != nil {
		value = replaceTokens(value, r.legacy, r.remap)
	}
	return value
}

// replaceTokens applies fn to the matches of pattern that are whole tokens:
// not glued to a letter, digit, dash or underscore.
func replaceTokens(value string, pattern *regexp.Regexp, fn func(string) string) string {
	locs := pattern.FindAllStringIndex(value, -1)
	if locs == nil {
		return value
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		if (loc[0] > 0 && isIDByte(value[loc[0]-1])) || (loc[1] < len(value) && isIDByte(value[loc[1]])) {
			continue
		}
		b.WriteString(value[last:loc[0]])
		b.WriteString(fn(value[loc[0]:loc[1]]))
		last = loc[1]
	}
	b.WriteString(value[last:])
	return b.String()
}

func isIDByte(c byte) bool {
	return c == '-' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func legacyPrefix(id string) string {
	prefix, _, found := strings.Cut(id, "-")
	if found && recordKinds[prefix] {
		return prefix
	}
	return "record"
}

func (r *idRemapper) count() int { return len(r.changed) }
