package scrub

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fake assembles a synthetic credential at runtime so no complete
// credential-shaped literal sits in source (keeps secret scanners quiet).
func fake(parts ...string) string { return strings.Join(parts, "") }

var fakeToken = fake("ghp_", "FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE0000")

// scrubText scrubs one text as a one-field example.
func scrubText(opts Options, text string) (string, error, Report) {
	s := New(opts)
	ex := s.Begin("test")
	out := ex.String("body", text)
	err := ex.End()
	return out, err, s.Report()
}

type detectorCase struct {
	name string
	in   string
	want string
}

func runDetectorCases(t *testing.T, opts Options, cases []detectorCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err, _ := scrubText(opts, tc.in)

			// Assert
			if err != nil {
				t.Fatalf("End: %v", err)
			}
			if got != tc.want {
				t.Fatalf("scrub(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestEmailDetector(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"plain", "mail alice@example.com.", "mail <EMAIL_1>."},
		{"case folds to one value", "Alice@Example.COM or alice@example.com", "<EMAIL_1> or <EMAIL_1>"},
		{"two values", "alice@example.com, bob@example.org", "<EMAIL_1>, <EMAIL_2>"},
		{"subdomain and plus", "ops+alerts@mail.example.net", "<EMAIL_1>"},
		{"in angle brackets", "Alice <alice@example.com>", "Alice <<EMAIL_1>>"},
		{"npm version is not an email", "pkg@1.2.3", "pkg@1.2.3"},
		{"scoped package", "@types/node", "@types/node"},
		{"no top-level domain", "user@localhost", "user@localhost"},
		{"cyrillic text untouched", "Почта не указана, звоните утром.", "Почта не указана, звоните утром."},
	})
}

func TestPhoneDetector(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"international spaces", "call +1 202 555 0143 now", "call <PHONE_1> now"},
		{"international parens", "+1 (202) 555-0143", "<PHONE_1>"},
		{"same number other format", "+1 202 555 0143 / +1-202-555-0143", "<PHONE_1> / <PHONE_1>"},
		{"parenthesised area code", "(202) 555-0143", "<PHONE_1>"},
		{"trunk prefix", "8 (800) 555-01-43", "<PHONE_1>"},
		{"three-three-four", "202-555-0143", "<PHONE_1>"},
		{"date", "2026-12-07", "2026-12-07"},
		{"time", "10:30:00", "10:30:00"},
		{"version", "v1.2.3", "v1.2.3"},
		{"short plus number", "+100500 points", "+100500 points"},
		{"plus words", "+7 days", "+7 days"},
		{"mixed separators", "202-555.0143", "202-555.0143"},
		{"bare digit run", "build 1234567890", "build 1234567890"},
		{"timestamp offset", "2026-12-07T10:00:00+03:00", "2026-12-07T10:00:00+03:00"},
	})
}

func TestIPv4Detector(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"plain", "host 192.0.2.10 down", "host <IPV4_1> down"},
		{"port kept", "198.51.100.7:8080", "<IPV4_1>:8080"},
		{"in url", "http://203.0.113.5/x", "http://<IPV4_1>/x"},
		{"two values", "192.0.2.1 and 192.0.2.2 and 192.0.2.1", "<IPV4_1> and <IPV4_2> and <IPV4_1>"},
		{"range dash", "192.0.2.1-192.0.2.9", "<IPV4_1>-<IPV4_2>"},
		{"version word", "version 1.2.3.4", "version 1.2.3.4"},
		{"v prefix", "v10.0.0.1", "v10.0.0.1"},
		{"release word", "Release 2.10.4.1", "Release 2.10.4.1"},
		{"russian version word", "версия 1.2.3.4", "версия 1.2.3.4"},
		{"five parts", "1.2.3.4.5", "1.2.3.4.5"},
		{"glued to word", "go1.22.3.4", "go1.22.3.4"},
		{"loopback", "127.0.0.1:8080", "127.0.0.1:8080"},
		{"unspecified", "0.0.0.0", "0.0.0.0"},
		{"netmask", "255.255.255.0", "255.255.255.0"},
		{"out of range", "999.1.1.1", "999.1.1.1"},
	})
}

func TestIPv6Detector(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"compressed", "addr 2001:db8::42 up", "addr <IPV6_1> up"},
		{"bracketed with port", "[2001:db8::1]:8443", "[<IPV6_1>]:8443"},
		{"same value long form", "2001:db8::1 2001:db8:0:0:0:0:0:1", "<IPV6_1> <IPV6_1>"},
		{"end of sentence", "use 2001:db8::7.", "use <IPV6_1>."},
		{"loopback", "::1", "::1"},
		{"cpp scope", "std::string and fmt::Debug", "std::string and fmt::Debug"},
		{"clock time", "10:30:45", "10:30:45"},
		{"mac address", "aa:bb:cc:dd:ee:ff", "aa:bb:cc:dd:ee:ff"},
		{"hex hash", "commit deadbeefcafe0123456789abcdef0123456789ab", "commit deadbeefcafe0123456789abcdef0123456789ab"},
	})
}

func TestHomePathDetector(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"windows", `C:\Users\alicetest\src\demo`, `C:\Users\<USER_1>\src\demo`},
		{"windows forward slashes", "c:/users/alicetest/src", "c:/users/<USER_1>/src"},
		{"json escaped", `"C:\\Users\\alicetest\\x"`, `"C:\\Users\\<USER_1>\\x"`},
		{"name with space inside path", `C:\Users\Jane Doe\Desktop`, `C:\Users\<USER_1>\Desktop`},
		{"linux", "/home/alicetest/.ssh/config", "/home/<USER_1>/.ssh/config"},
		{"macos", "/Users/alicetest/Library", "/Users/<USER_1>/Library"},
		{"same user two paths", "/home/alicetest and C:\\Users\\AliceTest", "/home/<USER_1> and C:\\Users\\<USER_1>"},
		{"end of sentence", "under /home/alicetest.", "under /home/<USER_1>."},
		{"public profile", `C:\Users\Public\Documents`, `C:\Users\Public\Documents`},
		{"doc stand-in", "/home/<name>/x and %USERPROFILE% and C:\\Users\\%USERNAME%", "/home/<name>/x and %USERPROFILE% and C:\\Users\\%USERNAME%"},
		{"not a home dir", "/var/homework/alice", "/var/homework/alice"},
		{"glued prefix", "/opt/myhome/alice", "/opt/myhome/alice"},
	})
}

func TestURLQueryDetector(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"query dropped", "see https://docs.example.org/guide?page=2&user=alice.", "see https://docs.example.org/guide."},
		{"fragment goes with the query", "https://example.org/a?x=1#top", "https://example.org/a"},
		{"no query", "http://localhost:8080/api/v1", "http://localhost:8080/api/v1"},
		{"bare question mark", "is it https://example.org/a?", "is it https://example.org/a?"},
		{"email in query dropped once", "https://example.org/r?to=alice@example.com", "https://example.org/r"},
	})
}

func TestSecretDetector(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"provider token", "used " + fakeToken + " today", "used <SECRET_1> today"},
		{"assignment keeps label", fake("DB_PASSWORD=", "hunter2hunter2"), "DB_PASSWORD=<SECRET_1>"},
		{"yaml value", fake("password: ", "hunter2hunter2"), "password: <SECRET_1>"},
		{"already redacted", "password=[redacted] and token: [redacted]", "password=[redacted] and token: [redacted]"},
		{"url userinfo", fake("https://alice:", "s3cr3tPassw0rd", "@git.example.org/x"), "https://<USER_1>:<SECRET_1>@git.example.org/x"},
		{"hex hash is not a token", "sha256 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "sha256 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"},
	})
}

func TestKnownNamesAndTerms(t *testing.T) {
	opts := Options{
		KnownHosts: []string{"build-host-07", "pc", "localhost", "root"},
		KnownUsers: []string{"alicetest", "Алиса"},
		DenyTerms:  []string{"Project Falcon"},
	}
	runDetectorCases(t, opts, []detectorCase{
		{"host", "deployed on build-host-07.", "deployed on <HOST_1>."},
		{"host case", "BUILD-HOST-07 rebooted", "<HOST_1> rebooted"},
		{"host prefix of longer word", "build-host-070", "build-host-070"},
		{"short and generic names ignored", "my pc runs localhost as root", "my pc runs localhost as root"},
		{"user word", "reviewed by alicetest", "reviewed by <USER_1>"},
		{"user shares placeholder with home path", `alicetest uses C:\Users\alicetest\x`, `<USER_1> uses C:\Users\<USER_1>\x`},
		{"cyrillic user case folded", "Привет, АЛИСА!", "Привет, <USER_1>!"},
		{"cyrillic word boundary", "Алисандра", "Алисандра"},
		{"deny term", "the project falcon launch", "the <TERM_1> launch"},
		{"user inside email stays in the email", "alicetest@example.com", "<EMAIL_1>"},
	})
}

func TestAllowTerms(t *testing.T) {
	opts := Options{
		KnownHosts: []string{"status-board"},
		AllowTerms: []string{"status-board", "alice@example.com", "status.example.org", fakeToken},
	}
	runDetectorCases(t, opts, []detectorCase{
		{"allowed host name", "open status-board", "open status-board"},
		{"allowed exact email", "alice@example.com and bob@example.com", "alice@example.com and <EMAIL_1>"},
		{"email around an allowed domain is still replaced", "ops@status.example.org", "<EMAIL_1>"},
		{"allow never exempts a credential", "token " + fakeToken, "token <SECRET_1>"},
	})
}

func TestPlaceholdersStableWithinExampleAndResetBetween(t *testing.T) {
	// Arrange
	s := New(Options{KnownHosts: []string{"build-host-07"}})

	// Act
	first := s.Begin("note")
	title := first.String("title", "bob@example.org on build-host-07")
	body := first.String("body", "alice@example.com wrote to bob@example.org from build-host-07")
	tags := first.Strings("tags", []string{"alice@example.com", "plain"})
	_ = first.End()
	second := s.Begin("note")
	other := second.String("body", "alice@example.com")
	_ = second.End()

	// Assert
	if title != "<EMAIL_1> on <HOST_1>" || body != "<EMAIL_2> wrote to <EMAIL_1> from <HOST_1>" {
		t.Fatalf("title=%q body=%q", title, body)
	}
	if tags[0] != "<EMAIL_2>" || tags[1] != "plain" {
		t.Fatalf("tags=%q", tags)
	}
	if other != "<EMAIL_1>" {
		t.Fatalf("second example = %q, want numbering to restart", other)
	}
	if got := first.Strings("x", nil); got != nil {
		t.Fatalf("nil slice = %v", got)
	}
}

func TestStringsDoesNotMutateInput(t *testing.T) {
	in := []string{"alice@example.com"}
	_ = New(Options{}).Begin("x").Strings("f", in)
	if in[0] != "alice@example.com" {
		t.Fatalf("input mutated: %q", in)
	}
}

const mixedFixture = "---\ntitle: Contact sheet\nowner: alice@example.com\nhost: build-host-07\n---\n" +
	"# Notes\n\nCall +1 202 555 0143 or (202) 555-0143. Server 192.0.2.10 and 2001:db8::42, " +
	"see https://docs.example.org/x?session=abc and C:\\Users\\alicetest\\repo.\n\n" +
	"```yaml\nendpoint: http://198.51.100.7:8080/api\nuser: alicetest\n```\n\n" +
	"Version 1.2.3.4 of the tool, sha 9f86d081884c7d65, time 10:30:00, Привет мир.\n"

func TestIdempotent(t *testing.T) {
	opts := Options{KnownHosts: []string{"build-host-07"}, KnownUsers: []string{"alicetest"}}
	inputs := []string{
		mixedFixture,
		"token " + fakeToken + " and " + fake("password=", "hunter2hunter2"),
	}
	for _, in := range inputs {
		// Arrange
		once, _, _ := scrubText(opts, in)

		// Act
		twice, _, report := scrubText(opts, once)

		// Assert
		if once != twice {
			t.Fatalf("second pass changed text\nonce:  %q\ntwice: %q", once, twice)
		}
		if report.Replacements != 0 {
			t.Fatalf("second pass counted %d replacements", report.Replacements)
		}
	}
}

func TestExistingPlaceholdersAreNotReused(t *testing.T) {
	got, _, _ := scrubText(Options{}, "<EMAIL_1> wrote to bob@example.org")
	if got != "<EMAIL_1> wrote to <EMAIL_2>" {
		t.Fatalf("got %q", got)
	}
}

func TestMarkdownFrontMatterAndCodeFences(t *testing.T) {
	// Arrange
	opts := Options{KnownHosts: []string{"build-host-07"}, KnownUsers: []string{"alicetest"}}

	// Act
	got, _, _ := scrubText(opts, mixedFixture)

	// Assert: structure kept, values inside front matter and fences replaced.
	want := "---\ntitle: Contact sheet\nowner: <EMAIL_1>\nhost: <HOST_1>\n---\n" +
		"# Notes\n\nCall <PHONE_1> or <PHONE_2>. Server <IPV4_1> and <IPV6_1>, " +
		"see https://docs.example.org/x and C:\\Users\\<USER_1>\\repo.\n\n" +
		"```yaml\nendpoint: http://<IPV4_2>:8080/api\nuser: <USER_1>\n```\n\n" +
		"Version 1.2.3.4 of the tool, sha 9f86d081884c7d65, time 10:30:00, Привет мир.\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestStrictMode(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		refused bool
	}{
		{"token refused", "used " + fakeToken, true},
		{"token inside a dropped query refused", "https://example.org/cb?access_token=" + fake("abcdefghij", "klmnopqrst"), true},
		{"already redacted kept", "password=[redacted]", false},
		{"personal data only kept", "alice@example.com on 192.0.2.1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err, report := scrubText(Options{Strict: true}, tc.text)

			// Assert
			if got := err != nil; got != tc.refused {
				t.Fatalf("refused=%v want %v (err %v)", got, tc.refused, err)
			}
			if tc.refused {
				var refused *RefusedError
				if !errors.As(err, &refused) || !errors.Is(err, ErrRefused) || refused.Section != "test" {
					t.Fatalf("err = %#v", err)
				}
				if report.Dropped != 1 || report.Changed != 0 || report.Sections["test"].Dropped != 1 {
					t.Fatalf("report = %+v", report)
				}
			}
		})
	}
}

func TestEndKeptReplacesInStrictMode(t *testing.T) {
	s := New(Options{Strict: true})
	ex := s.Begin("project")
	out := ex.String("repoUrl", fake("https://ci:", "s3cr3tPassw0rd", "@git.example.org/x.git"))
	ex.EndKept()
	ex.EndKept()
	if out != "https://<USER_1>:<SECRET_1>@git.example.org/x.git" {
		t.Fatalf("out = %q", out)
	}
	if r := s.Report(); r.Dropped != 0 || r.Changed != 1 || r.Examples != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestNonStrictReplacesAndEndIsIdempotent(t *testing.T) {
	s := New(Options{})
	ex := s.Begin("note")
	_ = ex.String("body", "used "+fakeToken)
	if err := ex.End(); err != nil {
		t.Fatalf("End: %v", err)
	}
	if err := ex.End(); err != nil {
		t.Fatalf("second End: %v", err)
	}
	if r := s.Report(); r.Examples != 1 || r.Changed != 1 || r.Detectors[KindSecret] != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestReportShapeAndText(t *testing.T) {
	// Arrange
	s := New(Options{KnownHosts: []string{"build-host-07"}})
	for _, text := range []string{"alice@example.com", "nothing here", "build-host-07 at 192.0.2.1"} {
		ex := s.Begin("note")
		ex.String("body", text)
		_ = ex.End()
	}
	ex := s.Begin("decision")
	ex.String("title", "bob@example.org")
	_ = ex.End()

	// Act
	report := s.Report()
	raw, err := json.Marshal(report)
	var text strings.Builder
	werr := report.WriteText(&text, "records")

	// Assert
	if err != nil || werr != nil {
		t.Fatalf("marshal %v write %v", err, werr)
	}
	if report.Examples != 4 || report.Changed != 3 || report.Replacements != 4 {
		t.Fatalf("report = %+v", report)
	}
	for _, kind := range Kinds() {
		if _, ok := report.Detectors[kind]; !ok {
			t.Fatalf("detectors miss %s", kind)
		}
	}
	if report.Sections["note"].Fields["body"] != 3 || report.Sections["decision"].Detectors[KindEmail] != 1 {
		t.Fatalf("sections = %+v", report.Sections)
	}
	wantText := "scrub (replace): 4 replacements in 3 of 4 records; 0 dropped (0 matches)\n" +
		"  email      2\n  ipv4       1\n  host       1\n" +
		"  decision: 1 of 1 changed, 0 dropped (title 1)\n" +
		"  note: 2 of 3 changed, 0 dropped (body 3)\n"
	if text.String() != wantText {
		t.Fatalf("text\n%s\nwant\n%s", text.String(), wantText)
	}
	if !strings.Contains(string(raw), `"version":1`) || !strings.Contains(string(raw), `"url_query":0`) {
		t.Fatalf("json = %s", raw)
	}
	// The copy is detached from the scrubber.
	report.Detectors[KindEmail] = 99
	if s.Report().Detectors[KindEmail] != 2 {
		t.Fatal("Report() returned shared maps")
	}
}

// TestNoPlantedValueLeaks scrubs every planted value and greps the output,
// the JSON report, the text report and the strict error for each of them.
func TestNoPlantedValueLeaks(t *testing.T) {
	planted := []string{
		fakeToken, "alice@example.com", "+1 202 555 0143", "192.0.2.10", "2001:db8::42",
		"alicetest", "build-host-07", "session=abc", fake("hunter2", "hunter2"),
	}
	text := strings.Join([]string{
		mixedFixture, "token " + fakeToken, fake("password: ", "hunter2hunter2"),
	}, "\n")
	for _, strict := range []bool{false, true} {
		// Arrange
		s := New(Options{Strict: strict, KnownHosts: []string{"build-host-07"}, KnownUsers: []string{"alicetest"}})
		ex := s.Begin("note")

		// Act
		out := ex.String("body", text)
		err := ex.End()
		raw, _ := json.Marshal(s.Report())
		var human strings.Builder
		_ = s.Report().WriteText(&human, "records")
		errText := ""
		if err != nil {
			errText = err.Error()
		}

		// Assert
		for _, value := range planted {
			for name, haystack := range map[string]string{"output": out, "json": string(raw), "text": human.String(), "error": errText} {
				if strings.Contains(haystack, value) {
					t.Fatalf("strict=%v: %s contains planted value %q", strict, name, value)
				}
			}
		}
	}
}

// TestLargeInputIsBounded scrubs about 1 MiB of mixed text and fails only on
// a pathological slowdown; the benchmark measures throughput.
func TestLargeInputIsBounded(t *testing.T) {
	text := strings.Repeat(mixedFixture, (1<<20)/len(mixedFixture)+1)
	opts := Options{KnownHosts: []string{"build-host-07"}, KnownUsers: []string{"alicetest"}}
	start := time.Now()
	out, _, report := scrubText(opts, text)
	elapsed := time.Since(start)
	if elapsed > 20*time.Second {
		t.Fatalf("1 MiB took %v", elapsed)
	}
	if strings.Contains(out, "alice@example.com") || report.Replacements == 0 {
		t.Fatalf("large input not scrubbed (%d replacements)", report.Replacements)
	}
	t.Logf("scrubbed %d bytes in %v (%.1f MiB/s), %d replacements",
		len(text), elapsed, float64(len(text))/(1<<20)/elapsed.Seconds(), report.Replacements)
	start = time.Now()
	again, _, _ := scrubText(opts, out)
	if again != out || time.Since(start) > 20*time.Second {
		t.Fatalf("rescrub of the large output changed it or took %v", time.Since(start))
	}
}

func BenchmarkScrubMixed(b *testing.B) {
	text := strings.Repeat(mixedFixture, 64)
	s := New(Options{KnownHosts: []string{"build-host-07"}, KnownUsers: []string{"alicetest"}})
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ex := s.Begin("bench")
		ex.String("body", text)
		_ = ex.End()
	}
}

func BenchmarkScrubCleanProse(b *testing.B) {
	text := strings.Repeat("The decision keeps the index derived and the writes atomic; nothing personal here. ", 512)
	s := New(Options{})
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ex := s.Begin("bench")
		ex.String("body", text)
		_ = ex.End()
	}
}

func TestHomeNames(t *testing.T) {
	text := `{"paths":["C:\Users\AliceTest\src","/home/bobtest/x","/home/alicetest/y","C:\Users\Public\z"]}`
	got := HomeNames(text)
	if strings.Join(got, ",") != "alicetest,bobtest" {
		t.Fatalf("HomeNames = %q", got)
	}
	if HomeNames("no paths here") != nil {
		t.Fatal("want nil for text without home paths")
	}
}
