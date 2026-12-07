package scrub

import (
	"regexp"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/redact"
)

// match is one candidate replacement: the byte range, the detector, the
// normalized value that keys its placeholder and the rank that resolves
// overlaps (lower wins).
type match struct {
	start, end int
	kind       Kind
	key        string
	rank       int
}

// detection is the result of one text: the accepted, non-overlapping matches
// in text order and how many credential patterns matched at all.
type detection struct {
	matches     []match
	credentials int
}

// kindRank resolves overlaps: a lower value wins. A dropped query string goes
// first so a token in it is dropped with it (strict mode still sees the
// credential); wide personal matches beat the known names inside them.
var kindRank = map[Kind]int{
	KindURLQuery: 0, KindSecret: 10, KindEmail: 20, KindHomePath: 30, KindIPv6: 40,
	KindIPv4: 50, KindPhone: 60, KindDenyTerm: 70, KindHost: 80, KindUser: 90,
}

// userInfoRank puts the user part of a URL ("https://alice@host") after the
// credential and before the e-mail detector, which would otherwise read
// "alice@host.example" as an address and keep the host's shape wrong.
const userInfoRank = 15

func newMatch(start, end int, kind Kind, key string) match {
	return match{start: start, end: end, kind: kind, key: key, rank: kindRank[kind]}
}

// placeholderPattern matches a placeholder this package writes. redactedMarker
// is the marker the brain stores in place of secrets at write time.
var placeholderPattern = regexp.MustCompile(`<(SECRET|EMAIL|PHONE|IPV4|IPV6|USER|HOST|TERM)_([0-9]{1,9})>`)

const redactedMarker = redact.Marker

// detect runs every detector over text and resolves overlaps.
func (s *Scrubber) detect(text string) detection {
	protected := protectedRanges(text)
	var candidates []match
	credentials := 0
	for _, span := range redact.Find(text) {
		start, ok := skipProtectedPrefix(span.Start, span.End, protected)
		if !ok {
			continue
		}
		credentials++
		candidates = append(candidates, newMatch(start, span.End, KindSecret, text[start:span.End]))
	}
	var personal []match
	personal = append(personal, findURLParts(text)...)
	personal = append(personal, findEmails(text)...)
	personal = append(personal, findHomePaths(text)...)
	personal = append(personal, findIPv6(text)...)
	personal = append(personal, findIPv4(text)...)
	personal = append(personal, findPhones(text)...)
	personal = append(personal, s.deny.find(text)...)
	personal = append(personal, s.hosts.find(text)...)
	personal = append(personal, s.users.find(text)...)
	allowed := s.allowRanges(text)
	for _, m := range personal {
		if overlapsAny(m.start, m.end, protected) || s.isAllowed(m, allowed) {
			continue
		}
		candidates = append(candidates, m)
	}
	return detection{matches: resolve(candidates), credentials: credentials}
}

// resolve keeps the best-ranked matches that do not overlap and returns them
// in text order.
func resolve(candidates []match) []match {
	if len(candidates) == 0 {
		return nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].rank != candidates[j].rank {
			return candidates[i].rank < candidates[j].rank
		}
		if candidates[i].start != candidates[j].start {
			return candidates[i].start < candidates[j].start
		}
		return candidates[i].end > candidates[j].end
	})
	// taken marks the bytes of accepted matches; checking a candidate costs
	// its own length, so the pass stays linear in the matched text.
	end := 0
	for _, c := range candidates {
		end = max(end, c.end)
	}
	taken := make([]bool, end)
	accepted := make([]match, 0, len(candidates))
	for _, c := range candidates {
		if isTaken(taken, c.start, c.end) {
			continue
		}
		for i := c.start; i < c.end; i++ {
			taken[i] = true
		}
		accepted = append(accepted, c)
	}
	sort.Slice(accepted, func(i, j int) bool { return accepted[i].start < accepted[j].start })
	return accepted
}

func isTaken(taken []bool, start, end int) bool {
	for i := start; i < end; i++ {
		if taken[i] {
			return true
		}
	}
	return false
}

type textRange struct{ start, end int }

// protectedRanges are the placeholders and redaction markers already in text.
// A personal match that touches one is skipped, so scrubbing is idempotent.
func protectedRanges(text string) []textRange {
	var out []textRange
	if strings.Contains(text, "<") {
		for _, loc := range placeholderPattern.FindAllStringIndex(text, -1) {
			out = append(out, textRange{loc[0], loc[1]})
		}
	}
	for from := 0; ; {
		i := strings.Index(text[from:], redactedMarker)
		if i < 0 {
			break
		}
		out = append(out, textRange{from + i, from + i + len(redactedMarker)})
		from += i + len(redactedMarker)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out
}

// skipProtectedPrefix moves a credential span past a placeholder or marker it
// starts with ("password=[redacted]"), and drops it when nothing is left.
func skipProtectedPrefix(start, end int, protected []textRange) (int, bool) {
	for {
		i := sort.Search(len(protected), func(k int) bool { return protected[k].start >= start })
		if i == len(protected) || protected[i].start != start {
			break
		}
		start = protected[i].end
	}
	return start, end-start > 0 && !overlapsAny(start, end, protected)
}

// overlapsAny reports whether [start, end) touches one of ranges, which are
// sorted by start and do not overlap each other.
func overlapsAny(start, end int, ranges []textRange) bool {
	i := sort.Search(len(ranges), func(k int) bool { return ranges[k].end > start })
	return i < len(ranges) && ranges[i].start < end
}

// allowRanges are the occurrences of allowed terms in text.
func (s *Scrubber) allowRanges(text string) []textRange {
	if len(s.allow) == 0 {
		return nil
	}
	lower := strings.ToLower(text)
	if len(lower) != len(text) {
		// Case folding changed byte lengths (rare non-ASCII); fall back to
		// exact-value checks only.
		return nil
	}
	var out []textRange
	for _, term := range s.allow {
		for from := 0; ; {
			i := strings.Index(lower[from:], term)
			if i < 0 {
				break
			}
			out = append(out, textRange{from + i, from + i + len(term)})
			from += i + len(term)
		}
	}
	return out
}

// isAllowed reports whether a personal match is an allowed term or lies
// inside one.
func (s *Scrubber) isAllowed(m match, allowed []textRange) bool {
	for _, term := range s.allow {
		if strings.EqualFold(m.key, term) {
			return true
		}
	}
	for _, r := range allowed {
		if r.start <= m.start && m.end <= r.end {
			return true
		}
	}
	return false
}
