package server

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/redact"
)

// Redaction of server log text. Log lines quote HTTP traffic, connection
// strings and the server's own credentials far more often than records do,
// so they get the ingest pass of internal/redact (curated patterns plus
// Authorization headers, bearer tokens and query-string tokens) and the
// patterns below for the credential formats this server issues. The extra
// patterns live here, not in internal/redact, so what the engine redacts in
// records and ingested text does not change.

// serverLogPatterns match credentials of this server and short key=value
// secrets. Group 1 is kept; the rest of the match becomes the marker. No
// pattern matches a value that starts with "[", so text already redacted is
// not touched again.
var serverLogPatterns = []*regexp.Regexp{
	// API, machine and refresh tokens (default prefix brain_, base64url) and
	// event-stream tickets (sset_). A display prefix (brain_ + 8 characters)
	// is shorter and stays readable. The token may be glued to a word
	// (x_brain_...), so the boundary is any non-alphanumeric character.
	regexp.MustCompile(`(^|[^A-Za-z0-9])(?:brain|sset)_[A-Za-z0-9_-]{16,}`),
	// The ticket of an event-stream URL.
	regexp.MustCompile(`(?i)([?&]ticket=)[^&#\s\[][^&#\s]*`),
	// The single-use download links (S6 §8; exports xpl_ and the audit CSV
	// acl_ since 0.34): such a value anywhere, and the link= query
	// parameter of a download URL.
	regexp.MustCompile(`(^|[^A-Za-z0-9])(?:dsl|xpl|acl)_[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`(?i)([?&]link=)[^&#\s\[][^&#\s]*`),
	// Device-flow codes in any key=value or key: value form.
	regexp.MustCompile(`(?i)(\b(?:device_code|user_code|devicecode|usercode)["']?\s*[:=]\s*["']?)[^\s"'&,;\[]+`),
	// Cookie and Set-Cookie header values, to the end of the line.
	regexp.MustCompile(`(?i)(\b(?:set-)?cookie["']?\s*[:=]\s*)[^\r\n\[][^\r\n]*`),
	// The web console's refresh cookie (httpapi.RefreshCookieName and its
	// loopback variant brain_rt) quoted outside a Cookie header.
	regexp.MustCompile(`((?:__Host-)?brain_rt["']?\s*[:=]\s*["']?)[^\s"'&,;\[]+`),
	// key=value secrets of any length (the shared pattern needs eight
	// characters); a DSN password is covered by the URL-credential pattern.
	regexp.MustCompile(`(?i)(\b[a-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|ticket|dsn)["']?\s*[:=]\s*["']?)[^\s"'&,;\[]+`),
}

// redactLogText redacts one message or string value of a server log record.
func redactLogText(text string) (string, int) {
	text, count := redact.ApplyIngest(text)
	if text == "" {
		return text, count
	}
	for _, pattern := range serverLogPatterns {
		text = pattern.ReplaceAllStringFunc(text, func(match string) string {
			count++
			return pattern.FindStringSubmatch(match)[1] + redact.Marker
		})
	}
	return text, count
}

// secretKeyHints mark attribute keys whose value is dropped whole: any key
// segment (between dots) that contains one of them after normalizeKeySegment,
// unless the segment ends in an idSuffix (token_id); see countKey for counts.
var secretKeyHints = []string{
	"password", "passwd", "secret", "token", "authorization", "cookie", "api_key", "apikey",
	"access_key", "credential", "private_key", "ticket", "dsn", "device_code", "user_code",
}

// idSuffixes end key segments that name the id of a credential, whatever
// the value.
var idSuffixes = []string{"_id", "_ids"}

// countSuffixes and countWords (plural hint words) end key segments that
// name a count or a lifetime (token_count, secret_ttl, refresh_tokens), but
// only a numeric or duration value is kept under them (countKey).
var (
	countSuffixes = []string{"_count", "_ttl"}
	countWords    = []string{"tokens", "secrets", "sessions", "tickets", "credentials", "cookies", "passwords"}
)

// secretKeyNames are dropped only as a whole key segment: "session" names a
// session credential, while "session_id" (a work-session id) stays readable;
// "auth" is the usual group of credentials (auth.key, auth.user).
var secretKeyNames = []string{"session", "sid", "auth"}

// secretKey reports a key (a dotted group path) any segment of which names a
// secret; every value under such a segment is dropped.
func secretKey(key string) bool {
	for _, segment := range strings.Split(key, ".") {
		if secretSegment(normalizeKeySegment(segment)) {
			return true
		}
	}
	return false
}

// countKey reports a key whose last segment names a count or a lifetime
// (token_count, secret_ttl, refresh_tokens): with a numeric or duration value
// it is not a secret; a string under it still is.
func countKey(key string) bool {
	segment := normalizeKeySegment(key[strings.LastIndex(key, ".")+1:])
	for _, suffix := range countSuffixes {
		if strings.HasSuffix(segment, suffix) {
			return true
		}
	}
	for _, word := range countWords {
		if segment == word || strings.HasSuffix(segment, "_"+word) {
			return true
		}
	}
	return false
}

func secretSegment(segment string) bool {
	for _, name := range secretKeyNames {
		if segment == name {
			return true
		}
	}
	for _, suffix := range idSuffixes {
		if strings.HasSuffix(segment, suffix) {
			return false
		}
	}
	for _, hint := range secretKeyHints {
		if strings.Contains(segment, hint) {
			return true
		}
	}
	return false
}

// normalizeKeySegment writes a key segment in lower snake case: camelCase
// words are split (tokenID, APIKey), and "-" and " " become "_" (x-api-key).
func normalizeKeySegment(segment string) string {
	runes := []rune(segment)
	var out strings.Builder
	for i, r := range runes {
		if unicode.IsUpper(r) && i > 0 {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				out.WriteByte('_')
			}
		}
		switch r {
		case '-', ' ':
			out.WriteByte('_')
		default:
			out.WriteRune(unicode.ToLower(r))
		}
	}
	return out.String()
}
