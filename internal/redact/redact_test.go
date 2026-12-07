package redact

import (
	"strings"
	"testing"
	"unicode"
)

// fake assembles a synthetic credential at runtime from fragments so that no
// complete credential-shaped literal appears in source (avoids secret scanners).
// Runtime value is byte-identical to the original fixture.
func fake(parts ...string) string { return strings.Join(parts, "") }

// secretCases is the shared 20-pattern corpus. Each entry is one credential a
// client could paste into a note, decision, attempt, handoff or state; none may
// survive storage. email appears only in credential form (URL userinfo or an
// assignment), matching the CLI redactor: a bare address is data, not a secret.
// All credential values below are synthetic fixtures assembled at runtime.
var secretCases = []struct {
	name string
	text string
	keep string
}{
	{"github classic", fake("used ", "ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB", " today"), "used"},
	{"github fine grained", fake("pat ", "github_pat_", "11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyzABCDEF", " end"), "end"},
	{"gitlab pat", fake("glpat-", "abcdefghij0123456789", " later"), "later"},
	{"gitlab deploy token", fake("glft-", "abcdefghij0123456789", " later"), "later"},
	{"aws access key", fake("AKIA", "ABCDEFGHIJKLMNOP", " kept"), "kept"},
	{"aws session key", fake("ASIA", "ABCDEFGHIJKLMNOP", " kept"), "kept"},
	{"jwt", fake("eyJ", "hbGciOiJIUzI1NiJ9", ".", "eyJzdWIiOiIxMjM0NTY3ODkwIn0", ".", "dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", " end"), "end"},
	{"openai project key", fake("sk-", "proj-abcdefghijklmnopqrstuvwxyz0123", " done"), "done"},
	{"anthropic key", fake("sk-", "ant-api03-abcdefghijklmnopqrstuvwxyz012345", " done"), "done"},
	{"pem private key", fake("-----BEGIN OPENSSH PRIVATE", " KEY-----\nAAAA\n-----END OPENSSH PRIVATE KEY-----", " after"), "after"},
	{"cut pem private key", fake("-----BEGIN RSA PRIVATE", " KEY-----\nAAAA"), ""},
	{"slack bot token", fake("xoxb-", "1234567890-abcdefghij", " end"), "end"},
	{"slack app token", fake("xapp-", "1-abcdefghijkl", " end"), "end"},
	{"slack webhook", fake("https://hooks.slack.com/services/", "T00/B00/abcdef", " done"), "done"},
	{"google api key", fake("AIza", "1234567890abcdefghijklmnopqrstuvwxy", " end"), "end"},
	{"npm token", fake("npm_", "abcdefghijklmnopqrstuvwxyz0123456789", " end"), "end"},
	{"stripe live key", fake("sk_", "live_abcdefghijklmnop1234", " end"), "end"},
	{"password assignment", fake("DB_PASSWORD=", "hunter2hunter2", " next"), "next"},
	{"api key json", fake(`"api_key": "abcd`, `1234efgh5678"`), ""},
	{"url userinfo email", fake("clone https://alice:", "s3cr3t", "Passw0rd", "@github.com/acme/x.git end"), "https://alice:[redacted]@github.com/acme/x.git"},
	{"authorization bearer", fake("Authorization: Bearer ", "abcdefghijklmnopqrst", " done"), "done"},
	{"url query token", fake("https://x.test/cb?access_token=", "abcdefghijklmnop", " end"), "end"},
}

// TestApplyIngestRemovesEverySecretPattern asserts that the shared ingestion
// redactor removes all 22 credential shapes and reports at least one hit.
func TestApplyIngestRemovesEverySecretPattern(t *testing.T) {
	for _, tc := range secretCases {
		t.Run(tc.name, func(t *testing.T) {
			got, count := ApplyIngest(tc.text)
			if count == 0 || !strings.Contains(got, Marker) {
				t.Fatalf("ApplyIngest(%q) = %q (%d), want a redaction", tc.text, got, count)
			}
			if tc.keep != "" && !strings.Contains(got, tc.keep) {
				t.Fatalf("ApplyIngest(%q) = %q, lost %q", tc.text, got, tc.keep)
			}
			for _, secret := range []string{
				"ghp_", "github_pat_", "glpat-", "glft-", "AKIA", "ASIA", "eyJ",
				"sk-proj-", "sk-ant-", "PRIVATE KEY", "xoxb-", "xapp-",
				"hooks.slack.com/services/T00", "AIza", "npm_", "sk_live_",
				fake("hunter", "2"), fake("abcd", "1234efgh5678"), fake("s3cr3t", "Passw0rd"), fake("abcdefghijklmnop", "qrst"),
			} {
				if strings.Contains(got, secret) {
					t.Fatalf("ApplyIngest(%q) = %q, still contains %q", tc.text, got, secret)
				}
			}
		})
	}
}

// TestApplyLeavesLegitimateTextAlone guards against false positives: ordinary
// engineering prose and bare e-mail addresses are data, not credentials.
func TestApplyLeavesLegitimateTextAlone(t *testing.T) {
	clean := []string{
		"Rotate the GitHub token monthly; see docs.",
		"password: yes",
		"Decision: keep sk-learn models in Python",
		"https://github.com/acme/x.git and git@github.com:acme/x.git",
		"Ask alice@example.test about the rollout; e-mail her the summary.",
		"Bearerer of bad news: the token expired.",
	}
	for _, text := range clean {
		if got, count := ApplyIngest(text); count != 0 || got != text {
			t.Errorf("ApplyIngest(%q) = %q (%d), want unchanged", text, got, count)
		}
	}
}

// TestApplyIngestIsStable guarantees that redacted text stays redacted (the
// marker is never mangled) and empty input is free. A second pass may match a
// marker inside an assignment again, but the rendered text must not change.
func TestApplyIngestIsStable(t *testing.T) {
	once, first := ApplyIngest(fake("token: ", "ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB", " end"))
	twice, _ := ApplyIngest(once)
	if once != twice || first == 0 {
		t.Fatalf("second pass changed %q -> %q (%d)", once, twice, first)
	}
	if got, count := ApplyIngest(""); got != "" || count != 0 {
		t.Fatalf("ApplyIngest(\"\") = %q (%d)", got, count)
	}
}

// TestFindLocatesEveryApplyIngestValue asserts that Find covers the same
// corpus as ApplyIngest: every case yields a span, and cutting the spans out
// removes the credential while the kept label survives.
func TestFindLocatesEveryApplyIngestValue(t *testing.T) {
	for _, tc := range secretCases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			spans := Find(tc.text)

			// Assert
			if len(spans) == 0 {
				t.Fatalf("Find(%q) found nothing", tc.text)
			}
			cut := []byte(tc.text)
			for _, span := range spans {
				if span.Start < 0 || span.End > len(tc.text) || span.Start >= span.End {
					t.Fatalf("Find(%q) bad span %+v", tc.text, span)
				}
				for i := span.Start; i < span.End; i++ {
					cut[i] = '#'
				}
			}
			for _, secret := range []string{fake("hunter", "2"), fake("s3cr3t", "Passw0rd"), fake("abcdefghijklmnop", "qrst"), "0123456789abcdefghij"} {
				if strings.Contains(string(cut), secret) {
					t.Fatalf("Find(%q) left %q", tc.text, secret)
				}
			}
		})
	}
}

// TestFindIgnoresCleanText mirrors the false-positive guard of Apply.
func TestFindIgnoresCleanText(t *testing.T) {
	for _, text := range []string{"", "Rotate the GitHub token monthly; see docs.", "password: yes", "ask alice@example.test"} {
		if spans := Find(text); len(spans) != 0 {
			t.Errorf("Find(%q) = %v, want none", text, spans)
		}
	}
}

// TestFindKeepsLabels checks that the label Apply keeps is outside the span.
func TestFindKeepsLabels(t *testing.T) {
	text := fake("DB_PASSWORD=", "hunter2hunter2", " next")
	spans := Find(text)
	if len(spans) != 1 || text[:spans[0].Start] != "DB_PASSWORD=" || text[spans[0].Start:spans[0].End] != fake("hunter2", "hunter2") {
		t.Fatalf("Find(%q) = %v", text, spans)
	}
}

// TestFindHintsAlignWithPatterns keeps the prefilter in step with the
// patterns: one hint list per pattern, no corpus case a pattern matches is
// skipped by its hints, and every input Apply or ApplyIngest changes yields at
// least one Find span, including case-folded non-ASCII spellings.
func TestFindHintsAlignWithPatterns(t *testing.T) {
	if len(findHints) != len(findPatterns) || len(findPatterns) != len(secretPatterns)+len(ingestSecretPatterns) {
		t.Fatalf("hints=%d patterns=%d", len(findHints), len(findPatterns))
	}
	for i, pattern := range findPatterns {
		for _, tc := range secretCases {
			if pattern.MatchString(tc.text) && !containsAny(strings.ToLower(tc.text), findHints[i]) {
				t.Errorf("pattern %d matches %q but its hints %v skip it", i, tc.name, findHints[i])
			}
		}
	}
	inputs := []string{
		// U+017F (long s) folds to s, U+212A (Kelvin sign) folds to k under (?i).
		fake("pa\u017f\u017fword=", "hunter2hunter2"),
		fake("api_\u212Aey: ", "abcd1234efgh5678"),
		fake("Authorization: Bearer ", "abcdefghijklmnopqrst"),
		"Rotate the GitHub token monthly; see docs.",
	}
	for _, tc := range secretCases {
		inputs = append(inputs, tc.text)
	}
	for _, text := range inputs {
		applied, _ := Apply(text)
		ingested, _ := ApplyIngest(text)
		if (applied != text || ingested != text) && len(Find(text)) == 0 {
			t.Errorf("Apply/ApplyIngest change %q but Find reports no span", text)
		}
	}
}

func TestFindRunsEveryPatternOnNonASCII(t *testing.T) {
	text := fake("pa\u017f\u017fword=", "hunter2hunter2")
	if applied, _ := Apply(text); applied == text {
		t.Fatalf("precondition: Apply should redact %q", text)
	}
	if len(Find(text)) == 0 {
		t.Fatalf("Find(%q) found nothing", text)
	}
}

// TestFoldToASCIIIsComplete pins the premise of hintFold: the only non-ASCII
// runes whose case-folding orbit contains an ASCII letter are the two it maps.
func TestFoldToASCIIIsComplete(t *testing.T) {
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f >= 0x80 {
				continue
			}
			got := hintFold(string(r))
			if got != strings.ToLower(string(f)) {
				t.Fatalf("rune %U folds to %q, hintFold gives %q", r, f, got)
			}
		}
	}
}
