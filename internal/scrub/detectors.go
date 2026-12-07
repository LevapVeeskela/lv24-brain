package scrub

import (
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// --- e-mail -----------------------------------------------------------------

const emailDomain = `[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*\.[a-z]{2,24}`

var (
	emailPattern = regexp.MustCompile(`(?i)[a-z0-9][a-z0-9._%+-]*@` + emailDomain)
	// emailEncodedPattern is the URL-encoded form "alice%40example.com".
	emailEncodedPattern = regexp.MustCompile(`(?i)[a-z0-9][a-z0-9._+-]*%40` + emailDomain)
)

// findEmails replaces ASCII e-mail addresses, plain or with the @ encoded as
// %40. The edges are checked against ASCII only, so an address glued to
// Cyrillic text is still found.
func findEmails(text string) []match {
	var out []match
	if strings.Contains(text, "@") {
		out = appendEmails(out, text, emailPattern)
	}
	if strings.Contains(text, "%40") {
		out = appendEmails(out, text, emailEncodedPattern)
	}
	return out
}

func appendEmails(out []match, text string, pattern *regexp.Regexp) []match {
	for _, loc := range pattern.FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && (isASCIIWord(text[start-1]) || strings.IndexByte(".%+-", text[start-1]) >= 0) {
			continue
		}
		if end < len(text) && (isASCIIWord(text[end]) || text[end] == '@') {
			continue
		}
		if strings.HasSuffix(text[:start], "://") {
			continue // URL user-info, handled by findURLParts
		}
		key := strings.ReplaceAll(strings.ToLower(text[start:end]), "%40", "@")
		out = append(out, newMatch(start, end, KindEmail, key))
	}
	return out
}

// --- URLs: user-info and dropped query strings --------------------------------

var urlPattern = regexp.MustCompile("(?i)\\b[a-z][a-z0-9+.-]{1,15}://[^\\s<>\"'`]+")

// findURLParts handles two parts of a URL. The user of the user-info
// ("https://alice:secret@host") becomes <USER_n>; the password is the
// credential detector's. The query string is dropped together with the
// fragment after it; without a query, a fragment is dropped only when it
// carries key=value pairs (an OAuth "#state=..&code=.."), so a plain anchor
// like "#installation" stays.
func findURLParts(text string) []match {
	if !strings.Contains(text, "://") {
		return nil
	}
	var out []match
	for _, loc := range urlPattern.FindAllStringIndex(text, -1) {
		end := loc[1]
		for end > loc[0] && strings.IndexByte(".,;:!?)]}'", text[end-1]) >= 0 {
			end--
		}
		url := text[loc[0]:end]
		if m, ok := urlUser(url, loc[0]); ok {
			out = append(out, m)
		}
		if m, ok := urlTail(url, loc[0]); ok {
			out = append(out, m)
		}
	}
	return out
}

// urlUser returns the user part of the URL's user-info, if any. Generic
// account names ("git" in git@host) are kept.
func urlUser(url string, offset int) (match, bool) {
	authority := url[strings.Index(url, "://")+3:]
	if i := strings.IndexAny(authority, "/?#"); i >= 0 {
		authority = authority[:i]
	}
	at := strings.LastIndexByte(authority, '@')
	if at <= 0 {
		return match{}, false
	}
	user := authority[:at]
	if i := strings.IndexByte(user, ':'); i >= 0 {
		user = user[:i]
	}
	if user == "" || genericNames[strings.ToLower(user)] || strings.HasPrefix(user, "<") {
		return match{}, false
	}
	start := offset + strings.Index(url, "://") + 3
	m := newMatch(start, start+len(user), KindUser, strings.ToLower(user))
	m.rank = userInfoRank
	return m, true
}

// urlTail returns the dropped query (with its fragment) or the dropped
// key=value fragment of a URL.
func urlTail(url string, offset int) (match, bool) {
	if q := strings.IndexByte(url, '?'); q >= 0 && len(url)-q > 1 {
		return newMatch(offset+q, offset+len(url), KindURLQuery, ""), true
	}
	if h := strings.IndexByte(url, '#'); h >= 0 && strings.Contains(url[h:], "=") {
		return newMatch(offset+h, offset+len(url), KindURLQuery, ""), true
	}
	return match{}, false
}

// --- home directory paths and UNC hosts --------------------------------------

var (
	// windowsHomePattern covers drive paths: C:\Users\, C:/Users/,
	// C:\\Users\\ (JSON) and C:\Documents and Settings\.
	windowsHomePattern = regexp.MustCompile(`(?i)\b[a-z]:[\\/]+(?:users|documents and settings)[\\/]+`)
	// mountedHomePattern covers the same profiles seen from WSL (/mnt/c/Users)
	// and Git Bash (/c/Users).
	mountedHomePattern = regexp.MustCompile(`(?i)(?:/mnt)?/[a-z]/users/+`)
	// unixHomePattern covers /home, /var/home (Silverblue), /Users and the
	// lowercase /users.
	unixHomePattern = regexp.MustCompile(`(?:/var)?/(?:home|Users|users)/+`)
	// uncPattern is \\host\share\ in plain text or JSON-escaped.
	uncPattern     = regexp.MustCompile(`\\{2,}([A-Za-z0-9][A-Za-z0-9.-]*)\\+[^\\/\s"'<>|]+\\+`)
	uncHomePattern = regexp.MustCompile(`(?i)^(?:users|documents and settings)\\+`)
)

// findHomePaths replaces the user name segment of a home directory path, so
// C:\Users\alice\src becomes C:\Users\<USER_1>\src, and the host of a UNC
// path. Windows profile names may contain spaces when the path continues
// after them ("C:\Users\Jane Doe\x"); Unix names stop at whitespace.
func findHomePaths(text string) []match {
	var out []match
	lower := strings.ToLower(text)
	if strings.Contains(lower, "users") || strings.Contains(lower, "documents and settings") {
		for _, loc := range windowsHomePattern.FindAllStringIndex(text, -1) {
			out = appendHome(out, text, loc[1], true)
		}
		for _, loc := range mountedHomePattern.FindAllStringIndex(text, -1) {
			if loc[0] > 0 && isPathWordByte(text[loc[0]-1]) {
				continue
			}
			out = appendHome(out, text, loc[1], true)
		}
	}
	if strings.Contains(text, "/home/") || strings.Contains(lower, "/users/") {
		for _, loc := range unixHomePattern.FindAllStringIndex(text, -1) {
			if loc[0] > 0 && isPathWordByte(text[loc[0]-1]) {
				continue
			}
			out = appendHome(out, text, loc[1], false)
		}
	}
	if strings.Contains(text, `\\`) {
		out = append(out, findUNC(text)...)
	}
	return out
}

func appendHome(out []match, text string, from int, windows bool) []match {
	if m, ok := homeName(text, from, windows); ok {
		return append(out, m)
	}
	return out
}

// findUNC replaces the host of \\host\share paths and the user of
// \\host\share\Users\<name>.
func findUNC(text string) []match {
	var out []match
	for _, loc := range uncPattern.FindAllStringSubmatchIndex(text, -1) {
		if loc[0] > 0 && (text[loc[0]-1] == ':' || isASCIIWord(text[loc[0]-1])) {
			continue
		}
		host := strings.ToLower(text[loc[2]:loc[3]])
		if !genericNames[host] {
			out = append(out, newMatch(loc[2], loc[3], KindHost, host))
		}
		if home := uncHomePattern.FindStringIndex(text[loc[1]:]); home != nil {
			out = appendHome(out, text, loc[1]+home[1], true)
		}
	}
	return out
}

// HomeNames returns the lowercase user names of the home directory paths in
// text, without duplicates, in order of appearance. A caller passes them as
// Options.KnownUsers so the same name is replaced outside paths too
// ("ssh alice@host" next to "/home/alice"). Generic account names never come
// back (they are left inside paths too).
func HomeNames(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range findHomePaths(text) {
		if m.kind == KindHomePath && !seen[m.key] {
			seen[m.key] = true
			out = append(out, m.key)
		}
	}
	return out
}

// homeName reads the name segment that starts at from. On a Windows profile
// a segment with spaces counts whole when the path continues after it.
func homeName(text string, from int, windows bool) (match, bool) {
	end := from
	for end < len(text) && strings.IndexByte("\\/\"'<>|:*?`,;()[]{}\r\n\t", text[end]) < 0 {
		end++
	}
	segment := text[from:end]
	continues := end < len(text) && (text[end] == '\\' || text[end] == '/')
	if !windows || !continues {
		if i := strings.IndexByte(segment, ' '); i >= 0 {
			segment = segment[:i]
		}
	}
	segment = strings.TrimRight(segment, ". ")
	if segment == "" || strings.ContainsAny(segment[:1], "$%{~.<") {
		return match{}, false
	}
	key := strings.ToLower(segment)
	if genericNames[key] {
		return match{}, false
	}
	return newMatch(from, from+len(segment), KindHomePath, key), true
}

func isPathWordByte(b byte) bool {
	return b == '_' || b == '.' || b == '-' || isASCIIWord(b)
}

// --- IPv4 ------------------------------------------------------------------

var (
	ipv4Pattern       = regexp.MustCompile(`[0-9]{1,3}(?:\.[0-9]{1,3}){3}`)
	versionContext    = regexp.MustCompile(`(?i)(?:\bversion|\bver\.?|\brelease|\bv|версия|версии|версию)\s*$`)
	versionLookBehind = 16
)

// findIPv4 replaces IPv4 addresses. Loopback, unspecified and netmask-like
// values are kept, and so is anything that reads like a version: a "v" or a
// word before it, a fifth dotted part, or "version"/"release" right before it.
func findIPv4(text string) []match {
	if !strings.Contains(text, ".") {
		return nil
	}
	var out []match
	for _, loc := range ipv4Pattern.FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && (isASCIIWord(text[start-1]) || text[start-1] == '.') {
			continue
		}
		if end < len(text) && (isASCIIWord(text[end]) || text[end] == '.' && end+1 < len(text) && isDigit(text[end+1])) {
			continue
		}
		if versionContext.MatchString(text[max(0, start-versionLookBehind):start]) {
			continue
		}
		addr, err := netip.ParseAddr(text[start:end])
		if err != nil || addr.IsLoopback() || addr.IsUnspecified() || addr.As4()[0] == 255 {
			continue
		}
		out = append(out, newMatch(start, end, KindIPv4, addr.String()))
	}
	return out
}

// --- IPv6 ------------------------------------------------------------------

var ipv6Pattern = regexp.MustCompile(`[0-9A-Fa-f.]*:[0-9A-Fa-f.:]*:[0-9A-Fa-f.:]*(?:%[0-9A-Za-z]+)?`)

// findIPv6 replaces IPv6 addresses. Candidates are maximal runs of hex digits,
// colons and dots; netip decides. Loopback and unspecified are kept, and so
// is a hex-letters-only value with fewer than three groups (Abc::Def), which
// is far more often a scoped identifier than an address.
func findIPv6(text string) []match {
	if strings.Count(text, ":") < 2 {
		return nil
	}
	var out []match
	for _, loc := range ipv6Pattern.FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		for start < end && text[start] == '.' {
			start++
		}
		for end > start && (text[end-1] == '.' || text[end-1] == ':') && !strings.HasSuffix(text[start:end], "::") {
			end--
		}
		value := text[start:end]
		if strings.Count(value, ":") < 2 || !looksLikeAddress(value) {
			continue
		}
		if isWordRuneBefore(text, start) || isWordRuneAfter(text, end) {
			continue
		}
		addr, err := netip.ParseAddr(value)
		if err != nil || !addr.Is6() || addr.IsLoopback() || addr.IsUnspecified() {
			continue
		}
		out = append(out, newMatch(start, end, KindIPv6, strings.ToLower(addr.String())))
	}
	return out
}

// looksLikeAddress requires a digit or at least three non-empty groups.
func looksLikeAddress(value string) bool {
	if strings.ContainsAny(value, "0123456789") {
		return true
	}
	groups := 0
	for _, group := range strings.Split(value, ":") {
		if group != "" {
			groups++
		}
	}
	return groups >= 3
}

// --- phone numbers -----------------------------------------------------------

var (
	phoneInternational = regexp.MustCompile(`\+[0-9]{1,3}(?:[ .-]?\(?[0-9]{1,5}\)?){2,7}`)
	phoneDoubleZero    = regexp.MustCompile(`00[0-9]{1,3}[ -][0-9]{1,5}[ -][0-9]{3,10}`)
	phoneParenthesised = regexp.MustCompile(`(?:[78][ .-]?)?\([0-9]{3,5}\)[ .-]?[0-9]{2,4}(?:[ .-]?[0-9]{2,4}){1,2}`)
	phoneTrunk         = regexp.MustCompile(`8[ -][0-9]{3}[ -][0-9]{3}[ -][0-9]{2}[ -][0-9]{2}`)
	phoneNANP          = regexp.MustCompile(`[0-9]{3}[.-][0-9]{3}[.-][0-9]{4}`)
	phonePatterns      = []*regexp.Regexp{phoneInternational, phoneDoubleZero, phoneParenthesised, phoneTrunk, phoneNANP}
)

// Phone numbers need an explicit shape: a leading + or 00, a parenthesised
// area code, the trunk form 8 912 345-67-89 / 8-029-123-45-67, or the 3-3-4
// form with one separator. Bare digit runs, dates, times and versions are not
// phone numbers here.
const (
	minPhoneDigits = 9
	maxPhoneDigits = 15
)

func findPhones(text string) []match {
	var out []match
	for _, pattern := range phonePatterns {
		for _, loc := range pattern.FindAllStringIndex(text, -1) {
			start, end := loc[0], loc[1]
			if !phoneEdgesOK(text, start, end, pattern == phoneInternational) {
				continue
			}
			value := text[start:end]
			if pattern == phoneNANP && value[3] != value[7] {
				continue
			}
			digits := onlyDigits(value)
			if len(digits) < minPhoneDigits || len(digits) > maxPhoneDigits {
				continue
			}
			out = append(out, newMatch(start, end, KindPhone, digits))
		}
	}
	return out
}

// phoneEdgesOK rejects a number glued to a word or to a longer number. A dot
// may precede a leading + ("тел.+7 ...").
func phoneEdgesOK(text string, start, end int, plus bool) bool {
	if start > 0 {
		prev := text[start-1]
		if isASCIIWord(prev) || prev == '+' || prev == '/' || prev == '-' || prev == '.' && !plus {
			return false
		}
	}
	if end < len(text) {
		next := text[end]
		if isASCIIWord(next) || (next == '.' || next == '-') && end+1 < len(text) && isDigit(text[end+1]) {
			return false
		}
	}
	return true
}

func onlyDigits(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if isDigit(s[i]) {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// --- known names and deny terms ---------------------------------------------

// termMatcher finds whole-word, case-insensitive occurrences of a term list.
// Each term is searched on its own, so a longer term rejected at a word edge
// never hides a shorter one inside it ("dev-alice" and "alice" in
// "mydev-alice").
type termMatcher struct {
	kind     Kind
	patterns []*regexp.Regexp
}

func newTermMatcher(kind Kind, terms []string) *termMatcher {
	t := &termMatcher{kind: kind}
	for _, term := range terms {
		t.patterns = append(t.patterns, regexp.MustCompile(`(?i)`+regexp.QuoteMeta(term)))
	}
	return t
}

func (t *termMatcher) find(text string) []match {
	if t == nil {
		return nil
	}
	var out []match
	for _, pattern := range t.patterns {
		for _, loc := range pattern.FindAllStringIndex(text, -1) {
			start, end := loc[0], loc[1]
			if isWordRuneBefore(text, start) || isWordRuneAfter(text, end) {
				continue
			}
			out = append(out, newMatch(start, end, t.kind, strings.ToLower(text[start:end])))
		}
	}
	return out
}

// --- character classes -------------------------------------------------------

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isASCIIWord(b byte) bool {
	return isDigit(b) || b == '_' || (b|0x20) >= 'a' && (b|0x20) <= 'z'
}

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func isWordRuneBefore(text string, i int) bool {
	if i <= 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return isWordRune(r)
}

func isWordRuneAfter(text string, i int) bool {
	if i >= len(text) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(text[i:])
	return isWordRune(r)
}
