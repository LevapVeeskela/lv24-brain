package httpapi

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// encodeURIComponent is JavaScript's encodeURIComponent for the test values:
// url.PathEscape plus the characters encodeURIComponent also escapes.
func encodeURIComponent(value string) string {
	return strings.NewReplacer("+", "%2B", "&", "%26", "=", "%3D", ":", "%3A", "@", "%40", "$", "%24", ",", "%2C", ";", "%3B").
		Replace(url.PathEscape(value))
}

// readReason reads bob's private note as the admin with the headers and
// returns the status and the reason stored in the newest read row.
func readReason(t *testing.T, f wp6Fixture, id string, headers map[string]string) (int, string) {
	t.Helper()
	status, payload := headerRequest(t, http.MethodGet, f.url+"/v1/notes/"+id, nil, f.admin, headers)
	if status != http.StatusOK {
		requireErrorCode(t, payload, "invalid_argument")
		return status, ""
	}
	rows := f.allAccessAudit(t, "?entityKind=note")
	for _, row := range rows {
		if row.Action == "read" && row.EntityID == id {
			return status, row.Reason
		}
	}
	t.Fatalf("no read row for %s: %+v", id, rows)
	return 0, ""
}

func TestAccessReasonEncodedHeader(t *testing.T) {
	long := strings.Repeat("я", 300)
	cases := []struct {
		name       string
		headers    map[string]string
		wantStatus int
		wantReason string
	}{
		{"cyrillic", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("проверка инцидента")}, http.StatusOK, "проверка инцидента"},
		{"chinese", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("事件审查")}, http.StatusOK, "事件审查"},
		{"emoji", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("audit 🔍 case")}, http.StatusOK, "audit 🔍 case"},
		{"percent sign", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("100% sure")}, http.StatusOK, "100% sure"},
		{"plus stays a plus", map[string]string{AccessReasonEncodedHeader: "a+b%2Bc"}, http.StatusOK, "a+b+c"},
		{"overlong is capped like X-Access-Reason", map[string]string{AccessReasonEncodedHeader: encodeURIComponent(long)}, http.StatusOK, strings.Repeat("я", maxAccessReasonRunes)},
		{"encoded wins over plain", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("encoded"), AccessReasonHeader: "plain"}, http.StatusOK, "encoded"},
		{"plain alone is unchanged", map[string]string{AccessReasonHeader: "plain reason"}, http.StatusOK, "plain reason"},
		{"bad percent-encoding", map[string]string{AccessReasonEncodedHeader: "case%ZZ"}, http.StatusBadRequest, ""},
		{"truncated escape", map[string]string{AccessReasonEncodedHeader: "case%E"}, http.StatusBadRequest, ""},
		{"invalid utf-8", map[string]string{AccessReasonEncodedHeader: "case%FF%FE"}, http.StatusBadRequest, ""},
		{"control character", map[string]string{AccessReasonEncodedHeader: "line%0Abreak"}, http.StatusBadRequest, ""},
		{"format character", map[string]string{AccessReasonEncodedHeader: "rtl%E2%80%AEtext"}, http.StatusBadRequest, ""},
		{"empty encoded is refused, never drops the plain reason", map[string]string{AccessReasonEncodedHeader: "", AccessReasonHeader: "plain"}, http.StatusBadRequest, ""},
		{"whitespace-only encoded is refused", map[string]string{AccessReasonEncodedHeader: "%20%09%20", AccessReasonHeader: "plain"}, http.StatusBadRequest, ""},
		{"line separator U+2028", map[string]string{AccessReasonEncodedHeader: "a%E2%80%A8b"}, http.StatusBadRequest, ""},
		{"paragraph separator U+2029", map[string]string{AccessReasonEncodedHeader: "a%E2%80%A9b"}, http.StatusBadRequest, ""},
		{"plain header drops U+2028 and U+2029 like control characters", map[string]string{AccessReasonHeader: "a\u2028b\u2029c"}, http.StatusOK, "abc"},
		{"persian word with ZWNJ is kept", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("بررسی\u200cها")}, http.StatusOK, "بررسی\u200cها"},
		{"ZWJ emoji sequence is kept", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("team 👨\u200d👩\u200d👧 case")}, http.StatusOK, "team 👨\u200d👩\u200d👧 case"},
		{"plain header keeps ZWNJ and ZWJ", map[string]string{AccessReasonHeader: "a\u200cb\u200dc"}, http.StatusOK, "a\u200cb\u200dc"},
		{"right-to-left override U+202E", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("a\u202eb")}, http.StatusBadRequest, ""},
		{"left-to-right isolate U+2066", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("a\u2066b")}, http.StatusBadRequest, ""},
		{"byte order mark U+FEFF", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("a\ufeffb")}, http.StatusBadRequest, ""},
		{"word joiner U+2060", map[string]string{AccessReasonEncodedHeader: encodeURIComponent("a\u2060b")}, http.StatusBadRequest, ""},
		{"plain header drops other format characters", map[string]string{AccessReasonHeader: "a\u202eb\ufeffc\u2066d"}, http.StatusOK, "abcd"},
		{"bad encoding is refused even with a plain reason", map[string]string{AccessReasonEncodedHeader: "%", AccessReasonHeader: "plain"}, http.StatusBadRequest, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a fresh server, so the newest read row is this one.
			f := newWP6Fixture(t, nil)
			id := f.note(t, "bob", "private", "private")
			// Act
			status, reason := readReason(t, f, id, tc.headers)
			// Assert
			if status != tc.wantStatus || reason != tc.wantReason {
				t.Fatalf("status %d reason %q (%d runes), want %d %q", status, reason, utf8.RuneCountInString(reason), tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func TestAccessReasonEncodedSatisfiesRequireReasonAndIsNotLogged(t *testing.T) {
	// Arrange
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f := newWP6Fixture(t, func(cfg *Config) { cfg.Logger, cfg.RequestLogger = logger, logger })
	id := f.note(t, "bob", "private", "private")
	f.putSetting(t, f.super, domain.SettingRequireReason, true, http.StatusOK)
	// Act
	status, reason := readReason(t, f, id, map[string]string{AccessReasonEncodedHeader: encodeURIComponent("сверка-7731")})
	bad, payload := headerRequest(t, http.MethodGet, f.url+"/v1/notes/"+id, nil, f.admin, map[string]string{AccessReasonEncodedHeader: "secret-7732%ZZ"})
	// Assert
	if status != http.StatusOK || reason != "сверка-7731" {
		t.Fatalf("require_reason with the encoded header = %d %q", status, reason)
	}
	if bad != http.StatusBadRequest || strings.Contains(string(payload), "7732") {
		t.Fatalf("bad encoding = %d %s (the value must not be echoed)", bad, payload)
	}
	for _, needle := range []string{"7731", "7732", "%D1"} {
		if strings.Contains(logs.String(), needle) {
			t.Fatalf("the log carries the reason %q:\n%s", needle, logs.String())
		}
	}
}
