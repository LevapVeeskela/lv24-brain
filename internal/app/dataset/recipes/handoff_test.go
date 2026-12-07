package recipes

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

func sesRef(project, id string) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindSession, ProjectID: project, ID: id}
}

// handoffFixture is one session with a kept handoff, two records written in
// it and a short event log.
func handoffFixture() (*fakeSource, fakeEvents) {
	src := newSource("alpha")
	s := session("alpha", "ses-1", "native-1", domain.CaptureExcerpt, domain.SessionOutcomeSuccess)
	s.Model = "model-x"
	s.Git = domain.SessionGit{Branch: "feat/queue", Commits: 2}
	s.Counters = domain.SessionCounters{Prompts: 3, ToolCalls: 4, ToolErrors: 1, FilesTouched: 2, RecordsWritten: 2}
	src.sessions = []domain.Session{s}
	src.handoffs = []domain.Handoff{handoff("alpha", "hnd-1", "native-1", "Moved the queue to SQLite and added a migration.", "Add a retention job", baseTime)}
	d := acceptedDecision("alpha", "dec-1", "Store the queue in SQLite", "The queue must survive restarts.")
	d.Session = "native-1"
	n := note("alpha", "note-1", "Queue file layout", "One table per queue.")
	n.Session = "native-1"
	src.decisions, src.notes = []domain.Decision{d}, []domain.Note{n}
	events := fakeEvents{"ses-1": {
		{At: baseTime, Kind: domain.SessionEventStart},
		promptEvent(1, "Move the queue to SQLite"),
		toolEvent(2, "Edit", "internal/queue/store.go", true, ""),
		toolEvent(3, "Bash", "go test ./...", false, "FAIL store_test"),
		{At: baseTime.Add(4 * time.Minute), Kind: domain.SessionEventStop},
	}}
	return src, events
}

func TestHandoffSummarisationHappyPath(t *testing.T) {
	// Arrange
	src, events := handoffFixture()

	// Act
	examples, skips := collect(t, handoffSummarisation{}, src, events)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
	want := domain.DatasetExample{
		Sources: []domain.DatasetSourceRef{sesRef("alpha", "ses-1"),
			{Kind: domain.DatasetKindHandoff, ProjectID: "alpha", ID: "hnd-1"},
			decRef("alpha", "dec-1", ""),
			{Kind: domain.DatasetKindNote, ProjectID: "alpha", ID: "note-1"}},
		GroupKeys:   []string{"session:alpha\x00native-1"},
		System:      handoffSystem,
		Instruction: handoffInstruction,
		Input: strings.Join([]string{
			"Harness: claude",
			"Model: model-x",
			"Outcome: success",
			"Branch: feat/queue",
			"Counters: 3 prompts, 4 tool calls (1 failed), 2 files touched, 0 subagents, 0 compactions",
			"Commits: 2",
			"Records written: 2",
			"- decision: Store the queue in SQLite",
			"- note: Queue file layout",
			"Events:",
			"- user: Move the queue to SQLite",
			"- tool Edit: internal/queue/store.go",
			"- tool Bash: go test ./... (failed)",
		}, "\n"),
		Output: "Moved the queue to SQLite and added a migration.\n\nNext: Add a retention job",
		Meta:   map[string]string{metaProject: "alpha"},
	}
	if fmt.Sprint(examples[0]) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", examples[0], want)
	}
	if strings.Contains(examples[0].Input, "FAIL store_test") {
		t.Error("failing tool output must not be quoted")
	}
	assertSkips(t, skips, map[string]int{})
}

func TestHandoffSummarisationSkipRulesAndAutomaticHandoffs(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	busy := domain.SessionCounters{Prompts: 1, ToolCalls: 1}
	mk := func(id, native string, counters domain.SessionCounters) domain.Session {
		s := session("alpha", id, native, domain.CaptureMetadata, domain.SessionOutcomeSuccess)
		s.Counters = counters
		return s
	}
	src.sessions = []domain.Session{
		mk("ses-noh", "native-noh", busy), mk("ses-auto", "native-auto", busy), mk("ses-two", "native-two", busy),
		mk("ses-unread", "native-unread", busy), mk("ses-empty", "native-empty", domain.SessionCounters{}),
	}
	src.handoffs = []domain.Handoff{
		handoff("alpha", "hnd-auto", "native-auto", "[auto] the last assistant message of the session", "", baseTime),
		handoff("alpha", "hnd-cp", "native-auto", "[checkpoint] compaction 1: goal: ship the queue", "", baseTime),
		handoff("alpha", "hnd-old", "native-two", "First kept summary of the work.", "", baseTime),
		handoff("alpha", "hnd-new", "native-two", "Second kept summary of the work.", "", baseTime.Add(time.Hour)),
		handoff("alpha", "hnd-cp2", "native-two", "[checkpoint] compaction 2: checkpoint text", "", baseTime.Add(2*time.Hour)),
		handoff("alpha", "hnd-unread", "native-unread", "Kept summary of an unreadable session.", "", baseTime),
		handoff("alpha", "hnd-empty", "native-empty", "Kept summary of an empty session.", "", baseTime),
	}
	events := fakeEvents{"ses-two": {promptEvent(1, "Ship the queue")}, "ses-empty": {}}

	// Act
	examples, skips := collect(t, handoffSummarisation{}, src, events)

	// Assert
	if len(examples) != 1 || examples[0].Output != "Second kept summary of the work." {
		t.Fatalf("examples = %+v", examples)
	}
	for _, ex := range examples {
		for _, src := range ex.Sources {
			if src.ID == "hnd-cp" || src.ID == "hnd-cp2" || src.ID == "hnd-auto" {
				t.Errorf("an automatic handoff became a source: %+v", src)
			}
		}
		if strings.Contains(ex.Output, "[checkpoint]") || strings.Contains(ex.Output, "[auto]") {
			t.Errorf("an automatic handoff became a target: %q", ex.Output)
		}
	}
	// ses-auto: the newest of its two handoffs (same time, larger id) is the
	// checkpoint, so its reason is counted.
	assertSkips(t, skips, map[string]int{SkipNoHandoff: 1, SkipCheckpoint: 1, SkipEarlierHandoff: 1,
		SkipEventsUnreadable: 1, SkipEmptyDigest: 1})
}

func TestHandoffSummarisationExcerptBudget(t *testing.T) {
	// Arrange
	src, _ := handoffFixture()
	long := strings.Repeat("x", 300)
	var log []domain.SessionEvent
	log = append(log, promptEvent(0, long))
	for i := 1; i < 14; i++ {
		log = append(log, promptEvent(i, fmt.Sprintf("prompt number %02d", i)))
	}

	// Act
	examples, _ := collect(t, handoffSummarisation{}, src, fakeEvents{"ses-1": log})

	// Assert
	input := examples[0].Input
	excerpt := input[strings.Index(input, "Events:"):]
	lines := strings.Split(excerpt, "\n")[1:]
	if len(lines) != handoffExcerptHead+handoffExcerptTail {
		t.Fatalf("excerpt lines = %d, want %d:\n%s", len(lines), handoffExcerptHead+handoffExcerptTail, excerpt)
	}
	// The 300-rune word does not fit: it is dropped whole, not cut.
	if first := strings.TrimPrefix(lines[0], listBullet); first != "user:"+cutMarker {
		t.Errorf("first line = %q, want the word replaced by the marker", first)
	}
	if lines[4] != "- user: prompt number 04" || lines[5] != "- user: prompt number 09" || lines[9] != "- user: prompt number 13" {
		t.Errorf("not the first five and last five events:\n%s", excerpt)
	}
}

func TestHandoffSummarisationWithoutEventReader(t *testing.T) {
	src, _ := handoffFixture()
	examples, skips := collect(t, handoffSummarisation{}, src, nil)
	if len(examples) != 1 || strings.Contains(examples[0].Input, "Events:") {
		t.Fatalf("examples = %+v", examples)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestHandoffSummarisationIsDeterministic(t *testing.T) {
	src := newSource("alpha", "beta")
	events := fakeEvents{}
	for i := range 20 {
		p := []string{"alpha", "beta"}[i%2]
		id, native := fmt.Sprintf("ses-%02d", i), fmt.Sprintf("native-%02d", i)
		s := session(p, id, native, domain.CaptureExcerpt, domain.SessionOutcomePartial)
		s.Counters.Prompts = i + 1
		src.sessions = append(src.sessions, s)
		src.handoffs = append(src.handoffs, handoff(p, fmt.Sprintf("hnd-%02d", i), native, phrase(uint64(i)*3+1, 12), phrase(uint64(i)*3+2, 5), baseTime))
		events[id] = []domain.SessionEvent{promptEvent(1, phrase(uint64(i)*3+3, 6)), toolEvent(2, "Bash", "go vet ./...", true, "")}
	}
	assertDeterministic(t, src, handoffSummarisation{}, dataset.BuildOptions{Events: events})
}

func TestHandoffSummarisationScrubsAndHonoursConsent(t *testing.T) {
	// Arrange
	src, events := handoffFixture()
	src.projects = append(src.projects, domain.Project{ID: "corp", Name: "corp", CreatedAt: baseTime, UpdatedAt: baseTime})
	src.handoffs[0].Summary = "Mailed the result to " + plantedEmail + " and pushed with " + plantedToken
	events["ses-1"] = append(events["ses-1"], toolEvent(5, "Edit", plantedHome+`\queue.go`, true, ""))
	corp := session("corp", "ses-corp", "native-corp", domain.CaptureExcerpt, domain.SessionOutcomeSuccess)
	corp.Counters.Prompts = 1
	src.sessions = append(src.sessions, corp)
	src.handoffs = append(src.handoffs, handoff("corp", "hnd-corp", "native-corp", "Corporate handoff text", "", baseTime))
	events["ses-corp"] = []domain.SessionEvent{promptEvent(1, "Corporate prompt")}
	consent := dataset.AllowProjects("test", "alpha")

	// Act
	out, res := fullBuild(t, src, handoffSummarisation{}, dataset.BuildOptions{Consent: consent, Events: events})
	_, strictRes := fullBuild(t, src, handoffSummarisation{}, dataset.BuildOptions{Consent: consent, Events: events, Scrub: scrub.Options{Strict: true}})

	// Assert
	assertScrubbed(t, out)
	if strings.Contains(out.data(), plantedToken) || strings.Contains(out.data(), "Corporate") || res.Manifest.Counts.Examples != 1 {
		t.Errorf("token or unconsented project leaked: %s", out.data())
	}
	if strictRes.Manifest.Counts.Examples != 0 || strictRes.Manifest.Counts.RejectedByRule[dataset.RuleScrubRefused] != 1 {
		t.Errorf("strict mode kept the example: %+v", strictRes.Manifest.Counts)
	}
}

func TestHandoffSummarisationScalesLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src := newSource("alpha", "beta")
		events := fakeEvents{}
		for i := range n {
			p := src.projects[i%2].ID
			id, native := fmt.Sprintf("ses-%05d", i), fmt.Sprintf("native-%05d", i)
			s := session(p, id, native, domain.CaptureExcerpt, domain.SessionOutcomeSuccess)
			s.Counters.Prompts = 1
			src.sessions = append(src.sessions, s)
			src.handoffs = append(src.handoffs, handoff(p, "hnd-"+id, native, phrase(uint64(i)*4+1, 14), "", baseTime))
			events[id] = []domain.SessionEvent{promptEvent(1, phrase(uint64(i)*4+2, 8))}
		}
		_, res := fullBuild(t, src, handoffSummarisation{}, dataset.BuildOptions{Events: events, ValidationPercent: 10})
		if res.Manifest.Counts.Candidates != n {
			t.Errorf("candidates = %d, want %d", res.Manifest.Counts.Candidates, n)
		}
	})
}

func TestHandoffSummarisationLeavesOutBrainMemoryCalls(t *testing.T) {
	// Arrange
	src, events := handoffFixture()
	events["ses-1"] = append(events["ses-1"],
		toolEvent(5, "Bash", `brain handoff "Moved the queue to SQLite and added a migration." --next "Add a retention job"`, true, ""),
		toolEvent(6, "mcp__lv24-brain__brain_handoff", "", true, ""),
		toolEvent(7, "brain_note", "", true, ""),
		toolEvent(8, "Bash", `C:\tools\brain.exe reflect submit <<'JSON'`, true, ""))

	// Act
	examples, skips := collect(t, handoffSummarisation{}, src, events)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d (skips %v)", len(examples), skips)
	}
	input := strings.ToLower(examples[0].Input)
	for _, part := range []string{"brain handoff", "brain_handoff", "brain_note", "reflect", "retention job"} {
		if strings.Contains(input, part) {
			t.Errorf("the input holds %q:\n%s", part, examples[0].Input)
		}
	}
}

func TestHandoffSummarisationAnswerInInputIsSkipped(t *testing.T) {
	// Arrange: a prompt pastes the summary; another pastes the next action.
	src, events := handoffFixture()
	events["ses-1"] = append(events["ses-1"], promptEvent(5, "Write: moved the queue to SQLite   and added a migration."))
	second := session("alpha", "ses-2", "native-2", domain.CaptureExcerpt, domain.SessionOutcomeSuccess)
	second.Counters.Prompts = 1
	src.sessions = append(src.sessions, second)
	src.handoffs = append(src.handoffs, handoff("alpha", "hnd-2", "native-2", "Summary of the second session.", "Rotate the signing key", baseTime))
	events["ses-2"] = []domain.SessionEvent{promptEvent(1, "Next we rotate the signing key")}

	// Act
	examples, skips := collect(t, handoffSummarisation{}, src, events)

	// Assert
	if len(examples) != 0 {
		t.Fatalf("examples = %+v", examples)
	}
	assertSkips(t, skips, map[string]int{SkipAnswerInInput: 2})
}

// longSummary is a handoff summary longer than one excerpt line.
func longSummary() string {
	words := make([]string, 0, 60)
	for i := range 60 {
		words = append(words, fmt.Sprintf("step%02d", i))
	}
	return "Moved the queue to SQLite: " + strings.Join(words, " ") + "."
}

func TestHandoffSummarisationLongAnswerInInput(t *testing.T) {
	summary := longSummary()
	prompts := map[string]string{
		// The whole summary is quoted: only the uncut line holds it.
		"quoted whole": "Please record this: " + summary,
		// The prompt starts like the summary and then diverges: the kept
		// text of the cut line is part of the summary.
		"quoted start": "Please record this: " + string([]rune(summary)[:250]) + " and then something else entirely",
	}
	for name, prompt := range prompts {
		t.Run(name, func(t *testing.T) {
			// Arrange
			src, _ := handoffFixture()
			src.handoffs[0].Summary = summary
			events := fakeEvents{"ses-1": {promptEvent(1, prompt), toolEvent(2, "Bash", "make", true, "")}}

			// Act
			examples, skips := collect(t, handoffSummarisation{}, src, events)

			// Assert
			if len(examples) != 0 {
				t.Fatalf("the answer stayed in the input: %q", examples[0].Input)
			}
			assertSkips(t, skips, map[string]int{SkipAnswerInInput: 1})
		})
	}
	// An unrelated long prompt still builds.
	src, _ := handoffFixture()
	src.handoffs[0].Summary = summary
	examples, _ := collect(t, handoffSummarisation{}, src, fakeEvents{"ses-1": {promptEvent(1, strings.Repeat("unrelated words here ", 20))}})
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
}

func TestHandoffSummarisationReviewedAutoHandoff(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	for _, native := range []string{"native-r", "native-u", "native-t", "native-c"} {
		s := session("alpha", "ses-"+native, native, domain.CaptureMetadata, domain.SessionOutcomeSuccess)
		s.Counters.Prompts = 2
		src.sessions = append(src.sessions, s)
	}
	reviewedAt := baseTime.Add(time.Hour)
	reviewed := handoff("alpha", "hnd-r", "native-r", "[auto] Rebuilt the index and fixed the ranking.", "", baseTime)
	reviewed.ReviewedAt = reviewedAt
	truncated := handoff("alpha", "hnd-t", "native-t", "[auto] Rebuilt the index and then started on the rank…", "", baseTime)
	truncated.ReviewedAt = reviewedAt
	checkpoint := handoff("alpha", "hnd-c", "native-c", "[checkpoint] compaction 1: goal: rebuild the index", "", baseTime)
	checkpoint.ReviewedAt = reviewedAt
	src.handoffs = []domain.Handoff{reviewed, truncated, checkpoint,
		handoff("alpha", "hnd-u", "native-u", "[auto] Unreviewed summary of the work.", "", baseTime)}

	// Act
	examples, skips := collect(t, handoffSummarisation{}, src, nil)

	// Assert: only the reviewed, complete auto handoff is a target.
	if len(examples) != 1 || examples[0].Output != "Rebuilt the index and fixed the ranking." {
		t.Fatalf("examples = %+v", examples)
	}
	assertSkips(t, skips, map[string]int{SkipAutoHandoff: 1, SkipTruncatedLabel: 1, SkipCheckpoint: 1})
}

func TestHandoffSummarisationCutNeverLeavesPartOfASecret(t *testing.T) {
	for name, secret := range straddleSecrets() {
		t.Run(name, func(t *testing.T) {
			// Arrange: the secret starts five runes before the cut of the
			// excerpt line ("- user: " is not counted; "user: " is).
			src, _ := handoffFixture()
			start := handoffEventRunes - len([]rune(cutMarker)) - 5 - len("user: ")
			events := fakeEvents{"ses-1": {promptEvent(1, straddle(start, secret))}}

			// Act
			out, res := fullBuild(t, src, handoffSummarisation{}, dataset.BuildOptions{Events: events})

			// Assert
			if res.Manifest.Counts.Examples != 1 {
				t.Fatalf("counts = %+v", res.Manifest.Counts)
			}
			assertNoSecretPart(t, out.data())
		})
	}
}

func TestIsBrainMemoryCall(t *testing.T) {
	cases := []struct {
		tool, target string
		want         bool
	}{
		{"Bash", `brain handoff "done" --next "more"`, true},
		{"Bash", `cd repo && brain reflect submit < file.json`, true},
		{"Bash", `"C:\bin\brain.exe" handoff "x"`, true},
		{"mcp__lv24-brain__brain_handoff", "", true},
		{"brain_reflect", "", true},
		{"Bash", "go test ./internal/app/brain/...", false},
		{"Edit", "docs/brain_handoff_notes.md", false},
		{"Bash", "brain open lv24-brain", false},
		{"Bash", "echo brainhandoff", false},
		{"Bash", `brain.cmd handoff "x"`, true},
		{"Bash", `& .\tools\brain.ps1 reflect submit`, true},
		{"Bash", `node dist/brain.js handoff "x"`, true},
		{"Bash", `npx lv24-brain handoff "x"`, true},
		{"Bash", `"$BRAIN" handoff "x"`, true},
		{"Bash", `$(which brain) reflect submit`, true},
		{"Bash", `lv24-brain-desktop handoff`, false},
		{"mem_save", "", true},
		{"mcp__engram__mem_session_summary", "", true},
		{"mcp__engram__mem_session_end", "", true},
		{"mem_session_finalize", "", true},
		{"mem_search", "", false},
		{"mcp__engram__mem_save_prompt", "", false},
	}
	for _, c := range cases {
		if got := isBrainMemoryCall(c.tool, c.target); got != c.want {
			t.Errorf("isBrainMemoryCall(%q, %q) = %v, want %v", c.tool, c.target, got, c.want)
		}
	}
}

func TestCutAtWord(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"short text", 20, "short text"},
		{"alpha beta gamma", 12, "alpha beta…"},
		{"alpha betagamma", 12, "alpha…"},
		{"averyveryverylongword", 10, "…"},
		{"alpha  beta", 8, "alpha…"},
		{"call " + plantedPhone + " now", 20, "call…"},
		{"call (029) 123-45-67 now", 18, "call…"},
		{"the plan version 2 now", 20, "the plan version…"}, // a trailing number goes too
	}
	for _, c := range cases {
		got := cutAtWord(c.in, c.n, cutMarker)
		if got != c.want || len([]rune(got)) > c.n {
			t.Errorf("cutAtWord(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
