package server

import (
	"bytes"
	"errors"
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
	// Arrange: a filter that blocks until a write went through.
	ring := NewLogRing(100, 1<<20)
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
