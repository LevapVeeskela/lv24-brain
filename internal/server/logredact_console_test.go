package server

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
)

// The web console's refresh cookie (S5 §4.1) never reaches a log, whether it
// is quoted in a Cookie or Set-Cookie header, bare, or as an attribute.
// Synthetic values only.
func TestLogHandlerRedactsConsoleRefreshCookies(t *testing.T) {
	value := fakeSecret("c2Vzc2lvbi1jb29raWUt", "bm90LWEtcmVhbC12YWx1ZQ")
	for _, name := range []string{httpapi.RefreshCookieName, httpapi.InsecureRefreshCookieName} {
		cases := []struct{ name, message string }{
			{"cookie header", "Cookie: " + name + "=" + value},
			{"set-cookie header", "Set-Cookie: " + name + "=" + value + "; Path=/; HttpOnly; Secure; SameSite=Strict"},
			{"bare pair", "rotated " + name + "=" + value + " for a browser"},
			{"json", `{"` + name + `":"` + value + `"}`},
		}
		for _, tc := range cases {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				// Arrange
				ring := NewLogRing(10, 1<<20)
				var out bytes.Buffer
				logger := slog.New(NewLogHandler(slog.NewTextHandler(&out, nil), ring))
				// Act
				logger.Info(tc.message, "detail", tc.message, "cookie", name+"="+value, "set_cookie", value)
				// Assert
				entry := ring.Logs(httpapi.LogFilter{})[0]
				stored := entry.Message + " " + entry.Attrs["detail"] + " " + entry.Attrs["cookie"] + " " + entry.Attrs["set_cookie"]
				if strings.Contains(out.String(), value) || strings.Contains(stored, value) {
					t.Fatalf("cookie value leaked: stderr %s; ring %s", out.String(), stored)
				}
			})
		}
	}
}
