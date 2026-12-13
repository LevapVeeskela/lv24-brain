package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
)

// The single-use dataset download link (S6 §8) never reaches a log: as a
// query parameter, bare, or as an attribute value. Synthetic values only.
func TestLogHandlerRedactsDatasetDownloadLinks(t *testing.T) {
	for _, prefix := range []string{"dsl_", "xpl_", "acl_"} {
		t.Run(prefix, func(t *testing.T) { testLinkRedaction(t, fakeSecret(prefix, "ZGF0YXNldC1saW5rLW5vdC1hLXJlYWw")) })
	}
}

// testLinkRedaction checks one link in every shape. The export (xpl_) and
// audit CSV (acl_) links of 0.34 follow the dataset link.
func testLinkRedaction(t *testing.T, link string) {
	cases := []struct{ name, message string }{
		{"download query", "GET /v1/datasets/dsj_0123456789abcdef01234567/download?link=" + link + "&x=1"},
		{"link first", "GET /v1/datasets/x/download?link=" + link},
		{"bare link", "minted " + link + " for a job"},
		{"json body", `{"url":"/v1/datasets/x/download?link=` + link + `","link":"` + link + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ring := NewLogRing(10, 1<<20)
			var out bytes.Buffer
			logger := slog.New(NewLogHandler(slog.NewTextHandler(&out, nil), ring))
			// Act
			logger.Info(tc.message, "detail", tc.message, "url", tc.message)
			// Assert
			entry := ring.Logs(httpapi.LogFilter{})[0]
			stored := entry.Message + " " + entry.Attrs["detail"] + " " + entry.Attrs["url"]
			if strings.Contains(out.String(), link) || strings.Contains(stored, link) {
				t.Fatalf("link leaked: stderr %s; ring %s", out.String(), stored)
			}
			if !strings.Contains(stored, "[redacted]") {
				t.Fatalf("nothing redacted: %s", stored)
			}
		})
	}
	t.Run("job ids stay readable", func(t *testing.T) {
		ring := NewLogRing(10, 1<<20)
		logger := slog.New(NewLogHandler(slog.NewTextHandler(&bytes.Buffer{}, nil), ring))
		logger.Info("dataset job failed", "dataset_job", "dsj_0123456789abcdef01234567")
		if got := ring.Logs(httpapi.LogFilter{})[0].Attrs["dataset_job"]; got != "dsj_0123456789abcdef01234567" {
			t.Fatalf("job id = %q", got)
		}
	})
}
