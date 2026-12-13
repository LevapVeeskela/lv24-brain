package server

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
)

// Synthetic secrets only, assembled at run time so no scanner flags the file.
func fakeSecret(parts ...string) string { return strings.Join(parts, "") }

func TestLogHandlerRedactsTheRingAndTheWrappedOutput(t *testing.T) {
	// Arrange
	ring := NewLogRing(10, 1<<20)
	var out bytes.Buffer
	logger := slog.New(NewLogHandler(slog.NewJSONHandler(&out, nil), ring))
	gitlab := fakeSecret("glpat-", "abcdefghijklmnopqrstuv")
	apiToken := fakeSecret("brain_", "0123456789abcdef0123456789abcdef")
	jwt := fakeSecret("eyJ", "hbGciOiJIUzI1NiJ9", ".eyJ", "zdWIiOiJ1c2VyIn0", ".", "c2lnbmF0dXJlLXZhbHVl")
	// Act
	logger.With("authorization", "Bearer "+jwt).Info("connector failed with "+gitlab,
		"token", apiToken,
		"error", errors.New("upstream said "+jwt),
		slog.Group("request", "password", "hunter2-example", "path", "/v1/notes"),
		"count", 3,
	)
	// Assert
	written := out.String()
	entries := ring.Logs(httpapi.LogFilter{})
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	stored := entries[0].Message
	for key, value := range entries[0].Attrs {
		stored += " " + key + "=" + value
	}
	for _, secret := range []string{gitlab, apiToken, jwt, "hunter2-example"} {
		if strings.Contains(written, secret) || strings.Contains(stored, secret) {
			t.Fatalf("secret %q leaked: output %s; ring %s", secret, written, stored)
		}
	}
	attrs := entries[0].Attrs
	if attrs["request.path"] != "/v1/notes" || attrs["count"] != "3" || attrs["token"] != "[redacted]" || attrs["request.password"] != "[redacted]" {
		t.Fatalf("attrs = %v", attrs)
	}
	if !strings.Contains(entries[0].Message, "[redacted]") || entries[0].Level != "INFO" || entries[0].Seq != 1 {
		t.Fatalf("entry = %+v", entries[0])
	}
}

func TestLogRingIsBoundedByCountAndBytes(t *testing.T) {
	// Arrange
	byCount := NewLogRing(3, 1<<20)
	bySize := NewLogRing(100, 3*(logEntryOverhead+len("INFO")+100))
	countLogger := slog.New(NewLogHandler(slog.NewTextHandler(&bytes.Buffer{}, nil), byCount))
	sizeLogger := slog.New(NewLogHandler(slog.NewTextHandler(&bytes.Buffer{}, nil), bySize))
	// Act
	for i := range 10 {
		countLogger.Info("record " + strings.Repeat("x", i))
		sizeLogger.Info(strings.Repeat("y", 100))
	}
	sizeLogger.Info(strings.Repeat("z", 10*maxLogMessageBytes))
	// Assert
	if got := byCount.Logs(httpapi.LogFilter{}); len(got) != 3 || got[0].Seq != 8 || got[2].Seq != 10 {
		t.Fatalf("count-bounded ring = %+v", got)
	}
	sized := bySize.Logs(httpapi.LogFilter{})
	if len(sized) == 0 || len(sized) > 3 {
		t.Fatalf("size-bounded ring kept %d records", len(sized))
	}
	if last := sized[len(sized)-1]; len(last.Message) > maxLogMessageBytes+len("…") {
		t.Fatalf("a record was not cut: %d bytes", len(last.Message))
	}
}

func TestLogRingFiltersAndSubscribes(t *testing.T) {
	// Arrange
	ring := NewLogRing(1000, 1<<20)
	logger := slog.New(NewLogHandler(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}), ring))
	entries, dropped, cancel := ring.Subscribe()
	defer cancel()
	// Act
	logger.Debug("debug detail")
	logger.Info("http request", "route", "GET /v1/graph")
	logger.Warn("readiness check failed")
	for range logSubscriberBuffer + 5 {
		logger.Error("burst")
	}
	// Assert
	if got := ring.Logs(httpapi.LogFilter{MinLevel: slog.LevelWarn, Limit: 1}); len(got) != 1 || got[0].Message != "burst" {
		t.Fatalf("warn+ newest = %+v", got)
	}
	if got := ring.Logs(httpapi.LogFilter{Query: "v1/GRAPH"}); len(got) != 1 || got[0].Message != "http request" {
		t.Fatalf("query = %+v", got)
	}
	if got := ring.Logs(httpapi.LogFilter{Since: time.Now().Add(time.Hour)}); len(got) != 0 {
		t.Fatalf("since in the future = %+v", got)
	}
	if first := <-entries; first.Message != "debug detail" {
		t.Fatalf("first streamed = %+v", first)
	}
	// 3 + 261 records were offered to a buffer of 256 before the first read.
	if dropped() != 3+logSubscriberBuffer+5-logSubscriberBuffer {
		t.Fatal("a slow subscriber must be told about skipped records")
	}
	ring.Close()
	for range entries {
	}
}

func TestLogHandlerRedactsServerCredentials(t *testing.T) {
	// Synthetic values only, assembled at run time.
	apiToken := fakeSecret("brain_", "Q2hhbmdlTWVOb3RBUmVhbFRva2Vu")
	ticket := fakeSecret("sset_", "dGlja2V0LW5vdC1hLXJlYWwtb25l")
	cases := []struct {
		name, message string
		secrets       []string
	}{
		{"authorization header", "upstream sent Authorization: Bearer " + apiToken, []string{apiToken}},
		{"bare api token", "token in body " + apiToken + " end", []string{apiToken}},
		{"event ticket query", "GET /v1/events?ticket=" + ticket + "&x=1", []string{ticket}},
		{"bare event ticket", "ticket " + ticket, []string{ticket}},
		{"session cookie", "Cookie: brain_session=c2Vzc2lvbi12YWx1ZQ; theme=dark", []string{"c2Vzc2lvbi12YWx1ZQ", "theme=dark"}},
		{"short password", "dial failed password=abc12 host=db", []string{"abc12"}},
		{"short secret", "config secret: k9", []string{"k9"}},
		{"device code", "poll device_code=ABCD-EFGH", []string{"ABCD-EFGH"}},
		{"user code json", `{"user_code":"WXYZ-1234"}`, []string{"WXYZ-1234"}},
		{"dsn", "open dsn=postgres://brain:pw@db/brain", []string{"pw@db"}},
	}
	keys := []string{"ticket", "session", "cookie", "dsn", "device_code", "user_code", "authorization", "http.session"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ring := NewLogRing(10, 1<<20)
			var out bytes.Buffer
			logger := slog.New(NewLogHandler(slog.NewTextHandler(&out, nil), ring))
			// Act: once as the message, once as a string attribute value.
			logger.Info(tc.message, "detail", tc.message)
			// Assert
			entries := ring.Logs(httpapi.LogFilter{})
			if len(entries) != 1 {
				t.Fatalf("entries = %+v", entries)
			}
			stored := entries[0].Message + " " + entries[0].Attrs["detail"]
			for _, secret := range tc.secrets {
				if strings.Contains(out.String(), secret) || strings.Contains(stored, secret) {
					t.Fatalf("%q leaked: stderr %s; ring %s", secret, out.String(), stored)
				}
			}
			if !strings.Contains(stored, "[redacted]") {
				t.Fatalf("nothing redacted: %s", stored)
			}
		})
	}
	t.Run("secret keys", func(t *testing.T) {
		ring := NewLogRing(10, 1<<20)
		var out bytes.Buffer
		logger := slog.New(NewLogHandler(slog.NewTextHandler(&out, nil), ring))
		args := []any{"session_id", "ses-2026-12-08-claude-0001"}
		for _, key := range keys {
			args = append(args, key, "plain-value-"+key)
		}
		logger.Info("keys", args...)
		attrs := ring.Logs(httpapi.LogFilter{})[0].Attrs
		for _, key := range keys {
			if attrs[key] != "[redacted]" || strings.Contains(out.String(), "plain-value-"+key) {
				t.Fatalf("key %s not redacted: ring %v; stderr %s", key, attrs, out.String())
			}
		}
		if attrs["session_id"] != "ses-2026-12-08-claude-0001" {
			t.Fatalf("a work-session id was redacted: %v", attrs)
		}
	})
}

type logPoint struct {
	X, Y int
	Tags []string
}

func TestLogHandlerPassesCleanValuesThroughUnchanged(t *testing.T) {
	// Arrange
	log := func(handler func(slog.Handler) slog.Handler) string {
		var out bytes.Buffer
		logger := slog.New(handler(slog.NewTextHandler(&out, &slog.HandlerOptions{
			ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
				if len(groups) == 0 && attr.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return attr
			},
		})))
		logger.With("component", "test").WithGroup("req").Info("clean record",
			"point", logPoint{X: 1, Y: 2, Tags: []string{"a", "b"}},
			"list", []int{1, 2, 3},
			"err", errors.New("plain failure"),
			slog.Group("inner", "n", 7, "name", "value"),
			"at", time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
		)
		return out.String()
	}
	// Act
	plain := log(func(next slog.Handler) slog.Handler { return next })
	wrapped := log(func(next slog.Handler) slog.Handler { return NewLogHandler(next, NewLogRing(10, 1<<20)) })
	// Assert
	if plain != wrapped {
		t.Fatalf("clean output changed:\nplain   %s\nwrapped %s", plain, wrapped)
	}
}

func TestLogRingReadsDoNotHoldTheWriteLock(t *testing.T) {
	// Arrange: the ring holds every record of the test, so the reader finds
	// "first" whether it runs before or after the writes.
	ring := NewLogRing(2000, 1<<20)
	logger := slog.New(NewLogHandler(slog.NewTextHandler(&bytes.Buffer{}, nil), ring))
	logger.Info("first")
	written := make(chan struct{})
	done := make(chan []httpapi.LogEntry)
	go func() {
		done <- ring.Logs(httpapi.LogFilter{Query: "first"})
	}()
	// Act: writes keep working while reads run.
	go func() {
		for range 1000 {
			logger.Info("more")
		}
		close(written)
	}()
	// Assert
	select {
	case <-written:
	case <-time.After(10 * time.Second):
		t.Fatal("log writes blocked")
	}
	if got := <-done; len(got) != 1 {
		t.Fatalf("read = %+v", got)
	}
}

type logCredentials struct {
	User     string
	Password string `json:"password"`
	TokenID  string `json:"token_id"`
}

func TestLogHandlerRedactsNonStringValuesAndSecretGroups(t *testing.T) {
	// Arrange: synthetic values only.
	apiToken := fakeSecret("brain_", "Z2x1ZWQtdG8tYS13b3JkLXRva2Vu")
	password := fakeSecret("pw-", "c3RydWN0LWZpZWxk")
	key := fakeSecret("key-", "Z3JvdXAtY2hpbGQta2V5")
	ring := NewLogRing(10, 1<<20)
	var out bytes.Buffer
	logger := slog.New(NewLogHandler(slog.NewJSONHandler(&out, nil), ring))
	// Act
	logger.Info("glued x_"+apiToken+" end",
		"creds", logCredentials{User: "alice", Password: password, TokenID: "tok_01"},
		"raw", []byte("Authorization: Bearer "+apiToken),
		slog.Group("auth", "key", key, "user", "alice"),
		"token_id", "tok_02",
		"settings", map[string]any{"nested": map[string]any{"api_key": key}},
	)
	logger.WithGroup("auth").Info("opened group", "key", key)
	logger.WithGroup("auth").With("key", key).Info("with attrs")
	// Assert
	stored := ""
	for _, entry := range ring.Logs(httpapi.LogFilter{}) {
		stored += entry.Message + " " + fmt.Sprint(entry.Attrs) + "\n"
	}
	for _, secret := range []string{apiToken, password, key, base64.StdEncoding.EncodeToString([]byte("Authorization: Bearer " + apiToken))} {
		if strings.Contains(out.String(), secret) || strings.Contains(stored, secret) {
			t.Fatalf("%q leaked:\nstderr %s\nring %s", secret, out.String(), stored)
		}
	}
	for _, kept := range []string{"tok_01", "tok_02", "alice"} {
		if !strings.Contains(out.String(), kept) || !strings.Contains(stored, kept) {
			t.Fatalf("%q was redacted:\nstderr %s\nring %s", kept, out.String(), stored)
		}
	}
	if !strings.Contains(stored, "glued x_[redacted] end") {
		t.Fatalf("glued token: %s", stored)
	}
}

func TestSecretKeySegments(t *testing.T) {
	cases := map[string]bool{
		"token": true, "token_id": false, "api_token": true, "refresh_token_id": false,
		"auth": true, "auth.key": true, "author": false, "session": true, "session_id": false,
		"http.password": true, "password_policy_id": false, "request_id": false, "ticket": true,
		"x-api-key": true, "access-key": true, "private-key": true, "access_key": true, "X-Api-Key": true,
		"apiKey": true, "APIKey": true, "tokenID": false, "sessionId": false, "token_count": true,
		"token_ttl": true, "token-id": false, "token_ids": false, "refreshToken": true,
	}
	for key, want := range cases {
		if got := secretKey(key); got != want {
			t.Errorf("secretKey(%q) = %v, want %v", key, got, want)
		}
	}
}

// logPrincipal has unexported fields only: its JSON form is {} and only
// the %+v form a TextHandler prints shows them.
type logPrincipal struct {
	user     string
	password string
}

type logEnvelope struct {
	Name  string
	Inner logPrincipal
	Extra map[string]any
}

// logBoth runs log against a TextHandler and a JSONHandler and returns, per
// handler, the wrapped output and the ring text.
func logBoth(t *testing.T, log func(*slog.Logger)) map[string][2]string {
	t.Helper()
	outputs := map[string][2]string{}
	handlers := map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(out *bytes.Buffer) slog.Handler { return slog.NewTextHandler(out, nil) },
		"json": func(out *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(out, nil) },
	}
	for name, newHandler := range handlers {
		ring := NewLogRing(10, 1<<20)
		var out bytes.Buffer
		log(slog.New(NewLogHandler(newHandler(&out), ring)))
		stored := ""
		for _, entry := range ring.Logs(httpapi.LogFilter{}) {
			stored += entry.Message + " " + fmt.Sprint(entry.Attrs) + "\n"
		}
		outputs[name] = [2]string{out.String(), stored}
	}
	return outputs
}

func TestLogHandlerRedactsPrintedFormsOfStructuredValues(t *testing.T) {
	// Arrange: synthetic values only.
	password := fakeSecret("S3", "CRET-", "dW5leHBvcnRlZA")
	key := fakeSecret("hy", "phen-", "a2V5LXZhbHVl")
	principal := logPrincipal{user: "alice", password: password}
	// Act
	outputs := logBoth(t, func(logger *slog.Logger) {
		logger.Info("structs",
			"principal", principal,
			"pointer", &principal,
			"nested", logEnvelope{Name: "outer", Inner: principal},
			"in_map", map[string]any{"who": principal},
			"in_slice", []any{&principal},
		)
		logger.Info("hyphens", "x-api-key", key, "access-key", key, "private-key", key, "access_key", key)
	})
	// Assert
	for name, pair := range outputs {
		for i, text := range pair {
			if strings.Contains(text, password) || strings.Contains(text, key) {
				t.Fatalf("%s output %d leaked:\n%s", name, i, text)
			}
			if !strings.Contains(text, "alice") || !strings.Contains(text, "outer") {
				t.Fatalf("%s output %d lost clean fields:\n%s", name, i, text)
			}
		}
	}
}

func TestLogHandlerKeepsCountsIdsAndNumbers(t *testing.T) {
	// Arrange: the count keys of real call sites (retention.go) and the
	// secret keys the server logs or quotes; synthetic values only.
	secret := fakeSecret("sec", "ret-", "dmFsdWUtb25l")
	big := uint64(12345678901234567890)
	// Act
	outputs := logBoth(t, func(logger *slog.Logger) {
		logger.Info("retention", "auth_revocations", 4, "refresh_tokens", 5, "api_tokens", 6,
			"tokens", 3, "token_count", 7, "tokenID", "tok_03", "session_id", "ses_01")
		logger.Info("any", "settings", map[string]any{"token_ttl": 15 * time.Minute, "tokens": 8, "size": big, "api_key": secret})
		logger.Info("secrets", "token", secret, "api_token", secret, "password", secret, "new_password", secret,
			"user_code", secret, "device_code", secret, "ticket", secret, "cookie", secret, "sid", secret,
			"session", secret, "secrets", secret, "refreshToken", secret)
	})
	// Assert
	for name, pair := range outputs {
		for i, text := range pair {
			if strings.Contains(text, secret) {
				t.Fatalf("%s output %d leaked:\n%s", name, i, text)
			}
			for _, kept := range []string{"refresh_tokens", "tok_03", "ses_01", "900000000000", "12345678901234567890"} {
				if !strings.Contains(text, kept) {
					t.Fatalf("%s output %d lost %q:\n%s", name, i, kept, text)
				}
			}
			for _, count := range []string{"auth_revocations", "refresh_tokens", "api_tokens", "tokens", "token_count"} {
				if strings.Contains(text, count+"="+redactedMarker()) || strings.Contains(text, `"`+count+`":"[redacted]"`) {
					t.Fatalf("%s output %d dropped the count %s:\n%s", name, i, count, text)
				}
			}
		}
	}
}

func redactedMarker() string { return "[redacted]" }

func TestLogHandlerKeepsTheMessageOfAnErrorWithASecret(t *testing.T) {
	// Arrange
	secret := fakeSecret("pw", "-", "ZXJyb3ItdmFsdWU")
	err := fmt.Errorf("dial example.test: %w", errors.New("password="+secret+" rejected"))
	// Act
	outputs := logBoth(t, func(logger *slog.Logger) { logger.Error("connect", "error", err) })
	// Assert
	for name, pair := range outputs {
		for i, text := range pair {
			if strings.Contains(text, secret) || !strings.Contains(text, "dial example.test: password=[redacted] rejected") {
				t.Fatalf("%s output %d:\n%s", name, i, text)
			}
		}
	}
}

func TestLogHandlerBoundsInspectedValues(t *testing.T) {
	// Arrange: a value past the bound is replaced with its size.
	large := map[string]string{"body": strings.Repeat("x", maxInspectedValueBytes)}
	// Act
	outputs := logBoth(t, func(logger *slog.Logger) {
		logger.Info("large", "value", large, "bytes", []byte(strings.Repeat("y", maxInspectedValueBytes+1)))
	})
	// Assert
	for name, pair := range outputs {
		for i, text := range pair {
			if strings.Contains(text, "xxxxxxxx") || strings.Contains(text, "yyyyyyyy") {
				t.Fatalf("%s output %d printed the large value", name, i)
			}
			if !strings.Contains(text, fmt.Sprintf("value of %d bytes not logged", maxInspectedValueBytes+len(`{"body":""}`))) ||
				!strings.Contains(text, fmt.Sprintf("value of %d bytes not logged", maxInspectedValueBytes+1)) {
				t.Fatalf("%s output %d has no size marker:\n%.300s", name, i, text)
			}
		}
	}
}

func TestCountAndLifetimeNamesKeepOnlyNumbers(t *testing.T) {
	// Arrange: _count and _ttl names keep numbers and durations only; _id
	// and _ids names keep strings too. Synthetic values only.
	secret := fakeSecret("S3", "CRET-", "Y291bnQtdHRs")
	// Act
	outputs := logBoth(t, func(logger *slog.Logger) {
		logger.Info("counts", "api_key_count", 3, "secret_ttl", 15*time.Minute,
			"settings", map[string]any{"api_key_count": 4, "secret_ttl": 5})
		logger.Info("strings", "secret_ttl", secret, "api_key_count", secret, "token_ids", "tok_04",
			"settings", map[string]any{"secret_ttl": secret, "api_key_count": secret, "token_id": "tok_05"})
	})
	// Assert
	for name, pair := range outputs {
		for i, text := range pair {
			if strings.Contains(text, secret) || !strings.Contains(text, "tok_04") || !strings.Contains(text, "tok_05") {
				t.Fatalf("%s output %d:\n%s", name, i, text)
			}
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(line, "counts") && strings.Contains(line, "[redacted]") {
					t.Fatalf("%s output %d dropped a count:\n%s", name, i, line)
				}
			}
		}
	}
}

// textSecret prints cleanly as JSON but carries a secret in its text form,
// which a TextHandler prints.
type textSecret struct{ value string }

func (textSecret) MarshalJSON() ([]byte, error) { return []byte(`"clean"`), nil }

func (s textSecret) MarshalText() ([]byte, error) { return []byte("password=" + s.value), nil }

func TestLogHandlerInspectsTheTextForm(t *testing.T) {
	// Arrange
	secret := fakeSecret("tx", "t-", "bWFyc2hhbC10ZXh0")
	// Act
	outputs := logBoth(t, func(logger *slog.Logger) { logger.Info("text form", "value", textSecret{value: secret}) })
	// Assert
	for name, pair := range outputs {
		for i, text := range pair {
			if strings.Contains(text, secret) || !strings.Contains(text, "password=[redacted]") {
				t.Fatalf("%s output %d:\n%s", name, i, text)
			}
		}
	}
}

func TestLogRingEpochNamesOneRing(t *testing.T) {
	first, second := NewLogRing(4, 0), NewLogRing(4, 0)
	if first.Epoch() == "" || len(first.Epoch()) > 64 || first.Epoch() != first.Epoch() {
		t.Fatalf("epoch = %q", first.Epoch())
	}
	if first.Epoch() == second.Epoch() {
		t.Fatalf("two rings share the epoch %q", first.Epoch())
	}
}
