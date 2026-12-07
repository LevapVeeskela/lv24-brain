package dataset_test

import (
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// Planted synthetic personal data and a fake credential.
var planted = []string{
	"alice@example.com",
	"192.0.2.10",
	"2001:db8::1",
	fakeToken,
	"build-host-7", // a session machine label
	"jdoe-test",    // a session user
	"alice-dev",    // a home directory user name
	"+1 202 555 0143",
}

func scrubSource() *fakeSource {
	s := &fakeSource{projects: []domain.Project{project("alpha")}}
	d := decision("alpha", "leaky", "Deploy from build-host-7 as jdoe-test",
		`Mail alice@example.com, call +1 202 555 0143, host 192.0.2.10 or 2001:db8::1; files in C:\Users\alice-dev\repo; key `+fakeToken,
		domain.DecisionAccepted)
	clean := decision("alpha", "clean", "Keep the queue small", "The queue grows under load and workers lag behind", domain.DecisionAccepted)
	s.decisions = []domain.Decision{d, clean}
	s.sessions = []domain.Session{{ID: "ses-1", ProjectID: "alpha", Harness: "codex", NativeID: "n1",
		Machine: "build-host-7", User: "jdoe-test", StartedAt: baseTime}}
	return s
}

func TestScrubAppliedToEveryOutput(t *testing.T) {
	for _, strict := range []bool{false, true} {
		// Act
		out, res := build(t, scrubSource(), rationale, dataset.BuildOptions{
			KeepRejected: true, ValidationPercent: 50, Scrub: scrub.Options{Strict: strict}})

		// Assert
		all := out.all()
		for _, value := range planted {
			if strings.Contains(all, value) || strings.Contains(all, strings.ReplaceAll(value, `\`, `\\`)) {
				t.Errorf("strict=%v: %q reached the output", strict, value)
			}
		}
		if strict {
			if res.Manifest.Counts.RejectedByRule[dataset.RuleScrubRefused] != 1 || res.Manifest.Counts.Examples != 1 {
				t.Fatalf("strict counts = %+v", res.Manifest.Counts)
			}
			continue
		}
		det := res.ScrubReport.Detectors
		for _, kind := range []scrub.Kind{scrub.KindEmail, scrub.KindIPv4, scrub.KindIPv6, scrub.KindSecret,
			scrub.KindHost, scrub.KindUser, scrub.KindHomePath, scrub.KindPhone} {
			if det[kind] == 0 {
				t.Errorf("detector %s counted nothing (%v)", kind, det)
			}
		}
		if !strings.Contains(all, "<EMAIL_1>") || !strings.Contains(all, "<SECRET_1>") {
			t.Fatal("placeholders missing from the data")
		}
		if res.Manifest.Scrub.Replacements == 0 || !strings.Contains(string(out.files[dataset.PathScrubReport]), `"email"`) {
			t.Fatal("the scrub report was not written")
		}
	}
}

func TestScrubCoversMetaAndConversation(t *testing.T) {
	// Arrange
	recipe := listRecipe(domain.DatasetShapeConversation, domain.DatasetExample{
		Sources: src("d1"),
		Messages: []domain.DatasetMessage{{Role: "system", Content: "You help."},
			{Role: "user", Content: "write to alice@example.com"}, {Role: "assistant", Content: "sent to alice@example.com"}},
		Meta: map[string]string{"host": "192.0.2.10"},
	})

	// Act
	out, _ := build(t, qualitySource(), recipe, dataset.BuildOptions{})

	// Assert
	all := out.all()
	if strings.Contains(all, "alice@example.com") || strings.Contains(all, "192.0.2.10") {
		t.Fatal("a conversation turn or a meta value was not scrubbed")
	}
	if strings.Count(string(out.files[dataset.PathTrain]), "<EMAIL_1>") != 2 {
		t.Fatalf("the same value must keep one placeholder across turns: %s", all)
	}
}
