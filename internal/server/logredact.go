package server

import (
	"regexp"
	"strings"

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
	// is shorter and stays readable.
	regexp.MustCompile(`()\b(?:brain|sset)_[A-Za-z0-9_-]{16,}`),
	// The ticket of an event-stream URL.
	regexp.MustCompile(`(?i)([?&]ticket=)[^&#\s\[][^&#\s]*`),
	// Device-flow codes in any key=value or key: value form.
	regexp.MustCompile(`(?i)(\b(?:device_code|user_code|devicecode|usercode)["']?\s*[:=]\s*["']?)[^\s"'&,;\[]+`),
	// Cookie and Set-Cookie header values, to the end of the line.
	regexp.MustCompile(`(?i)(\b(?:set-)?cookie["']?\s*[:=]\s*)[^\r\n\[][^\r\n]*`),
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
// that contains one of them.
var secretKeyHints = []string{
	"password", "passwd", "secret", "token", "authorization", "cookie", "api_key", "apikey",
	"credential", "private_key", "ticket", "dsn", "device_code", "user_code",
}

// secretKeyNames are dropped only as a whole key segment: "session" names a
// session credential, while "session_id" (a work-session id) stays readable.
var secretKeyNames = []string{"session", "sid"}

func secretKey(key string) bool {
	key = strings.ToLower(key)
	for _, hint := range secretKeyHints {
		if strings.Contains(key, hint) {
			return true
		}
	}
	segment := key[strings.LastIndex(key, ".")+1:]
	for _, name := range secretKeyNames {
		if segment == name {
			return true
		}
	}
	return false
}
