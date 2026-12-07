// Package scrub removes credentials and personal data from text that leaves
// the brain: a scrubbed exchange bundle (brain export --scrub) and, later, the
// training datasets of S6. It is pure and deterministic: no I/O, no network,
// no model. The detectors are pattern-based, so a pass is a best effort, not a
// guarantee; personal names in free text are not detected.
//
// Matches become typed placeholders (<EMAIL_1>, <HOST_2>, <USER_1>) that are
// stable within one example: the same value gets the same placeholder in every
// field of that example, different values get different numbers. Query strings
// of URLs are dropped. The report carries counts per detector, per section and
// per field, never the matched text.
package scrub

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Kind names one detector. The values are the report keys.
type Kind string

// The detectors, in report order.
const (
	KindSecret   Kind = "secret"
	KindEmail    Kind = "email"
	KindPhone    Kind = "phone"
	KindIPv4     Kind = "ipv4"
	KindIPv6     Kind = "ipv6"
	KindHomePath Kind = "home_path"
	KindHost     Kind = "host"
	KindUser     Kind = "user"
	KindURLQuery Kind = "url_query"
	KindDenyTerm Kind = "deny_term"
)

// Kinds returns every detector in report order.
func Kinds() []Kind {
	return []Kind{KindSecret, KindEmail, KindPhone, KindIPv4, KindIPv6, KindHomePath,
		KindHost, KindUser, KindURLQuery, KindDenyTerm}
}

// Tag is the placeholder family of a kind. A home directory path and a known
// user share USER, so one name keeps one placeholder across both detectors.
// KindURLQuery has no tag: the query is dropped, not replaced.
func (k Kind) Tag() string {
	switch k {
	case KindSecret:
		return "SECRET"
	case KindEmail:
		return "EMAIL"
	case KindPhone:
		return "PHONE"
	case KindIPv4:
		return "IPV4"
	case KindIPv6:
		return "IPV6"
	case KindHomePath, KindUser:
		return "USER"
	case KindHost:
		return "HOST"
	case KindDenyTerm:
		return "TERM"
	default:
		return ""
	}
}

// MinKnownTermRunes is the shortest known host or user name that is matched.
// Shorter names ("pc", "me") would replace ordinary words.
const MinKnownTermRunes = 3

// Options configure a Scrubber. Every list is optional.
type Options struct {
	// Strict refuses an example in which any credential pattern matched,
	// instead of replacing it (Example.End returns a *RefusedError).
	Strict bool
	// KnownHosts and KnownUsers are names the brain knows (machine labels,
	// session users, account names). They are replaced as whole words,
	// case-insensitively. Names shorter than MinKnownTermRunes and generic
	// words (root, admin, localhost, ...) are ignored.
	KnownHosts []string
	KnownUsers []string
	// DenyTerms are always replaced (<TERM_n>), as whole words.
	DenyTerms []string
	// AllowTerms are never replaced by a personal-data detector, for example
	// a public product name that looks like a host name. They never exempt a
	// credential.
	AllowTerms []string
}

// ErrRefused is the sentinel every strict-mode refusal wraps.
var ErrRefused = errors.New("scrub: example refused in strict mode")

// RefusedError reports a strict-mode refusal: a credential pattern matched in
// the example. It names the section and how many credentials matched, never
// the value.
type RefusedError struct {
	Section     string
	Credentials int
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("%v: %d credential match(es) in section %q", ErrRefused, e.Credentials, e.Section)
}

// Unwrap makes errors.Is(err, ErrRefused) true.
func (e *RefusedError) Unwrap() error { return ErrRefused }

// Scrubber holds the compiled detectors of one run and its report. It is not
// safe for concurrent use.
type Scrubber struct {
	strict bool
	hosts  *termMatcher
	users  *termMatcher
	deny   *termMatcher
	allow  []string
	report Report
}

// New compiles the detectors for one run.
func New(opts Options) *Scrubber {
	allow := normalizeTerms(opts.AllowTerms, 1, nil)
	allowSet := make(map[string]bool, len(allow))
	for _, term := range allow {
		allowSet[term] = true
	}
	return &Scrubber{
		strict: opts.Strict,
		hosts:  newTermMatcher(KindHost, normalizeTerms(opts.KnownHosts, MinKnownTermRunes, allowSet)),
		users:  newTermMatcher(KindUser, normalizeTerms(opts.KnownUsers, MinKnownTermRunes, allowSet)),
		deny:   newTermMatcher(KindDenyTerm, normalizeTerms(opts.DenyTerms, 1, nil)),
		allow:  allow,
		report: newReport(opts.Strict),
	}
}

// Strict reports whether the run refuses examples with credentials.
func (s *Scrubber) Strict() bool { return s.strict }

// Report returns a copy of the counts so far.
func (s *Scrubber) Report() Report { return s.report.clone() }

// Begin starts one example: a unit whose placeholders are numbered together
// (one exported record, one dataset example). section groups the counts in
// the report (a record kind or a recipe name).
func (s *Scrubber) Begin(section string) *Example {
	return &Example{
		scrubber: s,
		section:  section,
		ids:      map[string]int{},
		next:     map[string]int{},
		counts:   map[Kind]int{},
		fields:   map[string]int{},
	}
}

// Example scrubs the fields of one example and records its counts on End.
type Example struct {
	scrubber    *Scrubber
	section     string
	ids         map[string]int
	next        map[string]int
	counts      map[Kind]int
	fields      map[string]int
	credentials int
	ended       bool
	err         error
}

// String scrubs one field value. field names the location in the report.
func (e *Example) String(field, text string) string {
	if text == "" {
		return text
	}
	e.reserveExisting(text)
	found := e.scrubber.detect(text)
	e.credentials += found.credentials
	if len(found.matches) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, m := range found.matches {
		b.WriteString(text[last:m.start])
		b.WriteString(e.replacement(m))
		last = m.end
		e.counts[m.kind]++
		e.fields[field]++
	}
	b.WriteString(text[last:])
	return b.String()
}

// Strings scrubs a list field. It returns a new slice and never changes the
// input; nil stays nil.
func (e *Example) Strings(field string, values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = e.String(field, value)
	}
	return out
}

// End records the example in the report. In strict mode it returns a
// *RefusedError when a credential pattern matched; the caller drops the
// example. A second call returns the first result and counts nothing.
func (e *Example) End() error {
	if e.ended {
		return e.err
	}
	e.ended = true
	refused := e.scrubber.strict && e.credentials > 0
	e.scrubber.report.add(e.section, e.counts, e.fields, refused)
	if refused {
		e.err = &RefusedError{Section: e.section, Credentials: e.credentials}
	}
	return e.err
}

// EndKept records the example as kept even in strict mode, for structural
// lines a caller cannot drop (an exported project line). Its credentials are
// replaced like in the default mode. A call after End counts nothing.
func (e *Example) EndKept() {
	if e.ended {
		return
	}
	e.ended = true
	e.scrubber.report.add(e.section, e.counts, e.fields, false)
}

// replacement returns the placeholder of a match, numbering new values in the
// order they appear.
func (e *Example) replacement(m match) string {
	tag := m.kind.Tag()
	if tag == "" {
		return ""
	}
	key := tag + "\x00" + m.key
	n, ok := e.ids[key]
	if !ok {
		e.next[tag]++
		n = e.next[tag]
		e.ids[key] = n
	}
	return "<" + tag + "_" + strconv.Itoa(n) + ">"
}

// Reserve makes new placeholders of this example continue after the ones
// text already carries. A caller passes the whole example (for instance its
// JSON line) before scrubbing the first field, so a literal "<EMAIL_1>" in a
// later field never collides with a value replaced in an earlier one.
func (e *Example) Reserve(text string) { e.reserveExisting(text) }

// reserveExisting makes new placeholders continue after the ones a text
// already carries, so scrubbing scrubbed text never reuses a number.
func (e *Example) reserveExisting(text string) {
	if !strings.Contains(text, "<") {
		return
	}
	for _, sub := range placeholderPattern.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(sub[2])
		if err == nil && n > e.next[sub[1]] {
			e.next[sub[1]] = n
		}
	}
}

// normalizeTerms trims, lowercases and de-duplicates terms, drops the ones
// shorter than minRunes, the generic words and the allowed ones, and sorts the
// rest longest first so the output is deterministic.
func normalizeTerms(terms []string, minRunes int, allowed map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, term := range terms {
		term = strings.ToLower(strings.TrimSpace(term))
		if len([]rune(term)) < minRunes || seen[term] || allowed[term] {
			continue
		}
		if minRunes >= MinKnownTermRunes && (genericNames[term] || isAllDigits(term)) {
			continue
		}
		seen[term] = true
		out = append(out, term)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// genericNames are account and host names too common to replace as known
// names, and the stand-ins docs use in home paths.
var genericNames = map[string]bool{
	// Stand-ins and built-in profiles.
	"default": true, "default user": true, "all users": true, "public": true, "shared": true,
	"name": true, "username": true, "yourname": true, "your-name": true, "your_name": true,
	"you": true, "me": true, "nobody": true, "unknown": true, "system": true, "localhost": true,
	// Administrative and test accounts.
	"admin": true, "administrator": true, "root": true, "user": true, "users": true,
	"guest": true, "test": true,
	// Service, image and OS accounts (containers, CI, cloud images).
	"node": true, "ubuntu": true, "debian": true, "pi": true, "vscode": true, "ec2-user": true,
	"app": true, "git": true, "postgres": true, "mysql": true, "redis": true, "nginx": true,
	"www-data": true, "runner": true, "builder": true, "docker": true,
	// Words that are also common machine labels.
	"dev": true, "server": true, "desktop": true, "laptop": true, "home": true, "work": true,
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
