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

// unreportedTool is a tool event whose result the harness did not report.
func unreportedTool(minute int, tool, target string) domain.SessionEvent {
	return domain.SessionEvent{At: baseTime.Add(time.Duration(minute) * time.Minute), Kind: domain.SessionEventTool, Tool: tool, Target: target}
}

func oneFullSession() *fakeSource {
	src := newSource("alpha")
	src.sessions = []domain.Session{session("alpha", "ses-1", "native-1", domain.CaptureFull, domain.SessionOutcomeSuccess)}
	return src
}

func TestSessionTrajectoriesHappyPath(t *testing.T) {
	// Arrange
	src := oneFullSession()
	rejected := withSession(positiveTakeaway("alpha", "tk-rej", "Rejected trigger text", "Rejected recommendation text"), "native-1")
	rejected.Status = domain.TakeawayRejected
	src.takeaways = []domain.Takeaway{
		withSession(positiveTakeaway("alpha", "tk-born", "Running the queue tests", "Use a temp dir"), "native-1"),
		withSession(negativeTakeaway("alpha", "tk-neg", "Editing generated files", "Regenerate from the template"), "native-1"),
		withSession(positiveTakeaway("alpha", "tk-other", "Another session trigger", "Another session advice"), "native-2"),
		rejected,
	}
	events := fakeEvents{"ses-1": {
		{At: baseTime, Kind: domain.SessionEventStart},
		toolEvent(1, "Read", "README.md", true, ""),
		promptEvent(2, "Add a retention job to the queue"),
		promptEvent(3, "Keep seven days"),
		toolEvent(4, "Edit", "internal/queue/retention.go", true, ""),
		toolEvent(5, "Bash", "go test ./internal/queue/", false, "FAIL TestRetention\r\nexpected 7"),
		{At: baseTime.Add(6 * time.Minute), Kind: domain.SessionEventCompact, Trigger: "auto"},
		promptEvent(7, "Fix the failing test"),
		toolEvent(8, "Edit", "internal/queue/retention.go", true, ""),
		promptEvent(9, "Thanks"),
		{At: baseTime.Add(10 * time.Minute), Kind: domain.SessionEventEnd},
	}}

	// Act
	examples, skips := collect(t, sessionTrajectories{}, src, events)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
	want := domain.DatasetExample{
		Sources:   []domain.DatasetSourceRef{sesRef("alpha", "ses-1"), tkRef("alpha", "tk-born", ""), tkRef("alpha", "tk-neg", "")},
		GroupKeys: []string{"session:alpha\x00native-1"},
		Messages: []domain.DatasetMessage{
			{Role: "user", Content: "Add a retention job to the queue\n\nKeep seven days"},
			{Role: "assistant", Content: "[tool] Edit: internal/queue/retention.go\n[tool] Bash: go test ./internal/queue/"},
			{Role: "user", Content: "[observation] Edit (ok)\n[observation] Bash (failed): FAIL TestRetention expected 7\n\nFix the failing test"},
			{Role: "assistant", Content: "[tool] Edit: internal/queue/retention.go"},
		},
		Meta: map[string]string{metaProject: "alpha", metaOutcome: "success", metaSet: "main", metaHarness: "claude",
			metaTakeaways: "do: Use a temp dir\navoid: Editing generated files -> Regenerate from the template"},
	}
	if fmt.Sprint(examples[0]) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", examples[0], want)
	}
	for _, m := range examples[0].Messages {
		if m.Role == domain.DatasetRoleSystem {
			t.Error("a system turn was emitted")
		}
		if m.Role == domain.DatasetRoleAssistant && (strings.Contains(m.Content, markerObservation) || strings.Contains(m.Content, statusOK)) {
			t.Errorf("an assistant turn holds a tool result: %q", m.Content)
		}
	}
	assertSkips(t, skips, map[string]int{})
}

func TestSessionTrajectoriesSkipRules(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	add := func(id string, capture domain.CaptureLevel, outcome domain.SessionOutcome) {
		src.sessions = append(src.sessions, session("alpha", id, "native-"+id, capture, outcome))
	}
	add("ses-meta", domain.CaptureMetadata, domain.SessionOutcomeSuccess)
	add("ses-excerpt", domain.CaptureExcerpt, domain.SessionOutcomeSuccess)
	add("ses-unknown", domain.CaptureFull, "")
	add("ses-abandoned", domain.CaptureFull, domain.SessionOutcomeAbandoned)
	add("ses-unread", domain.CaptureFull, domain.SessionOutcomeSuccess)
	add("ses-notext", domain.CaptureFull, domain.SessionOutcomePartial)
	add("ses-prompts", domain.CaptureFull, domain.SessionOutcomeSuccess)
	add("ses-failed", domain.CaptureFull, domain.SessionOutcomeFailed)
	add("ses-ok", domain.CaptureFull, domain.SessionOutcomePartial)
	events := fakeEvents{
		"ses-notext":  {{At: baseTime, Kind: domain.SessionEventPrompt, Chars: 12}, toolEvent(2, "Bash", "ls", true, "")},
		"ses-prompts": {promptEvent(1, "Only a question"), promptEvent(2, "And another one")},
		"ses-failed":  {promptEvent(1, "Try the risky migration"), toolEvent(2, "Bash", "migrate up", false, "migration failed")},
		"ses-ok":      {promptEvent(1, "Rename the package"), toolEvent(2, "Bash", "go build ./...", true, "")},
	}

	// Act
	out, res := fullBuild(t, src, sessionTrajectories{}, dataset.BuildOptions{Events: events})

	// Assert: failed sessions stay out of the files by default.
	lines := jsonLines(t, out.data())
	if len(lines) != 1 || lines[0]["meta"].(map[string]any)[metaOutcome] != "partial" {
		t.Fatalf("lines = %v", lines)
	}
	assertSkips(t, res.Manifest.Counts.Skipped, map[string]int{SkipCaptureNotFull: 2, SkipNoOutcome: 1, SkipOutcomeOther: 1,
		SkipOutcomeFailed: 1, SkipEventsUnreadable: 1, SkipPromptTextMissing: 1, SkipEmptyTranscript: 1})
}

func TestSessionTrajectoriesIncludeFailedOption(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.sessions = []domain.Session{session("alpha", "ses-f", "native-f", domain.CaptureFull, domain.SessionOutcomeFailed)}
	events := fakeEvents{"ses-f": {promptEvent(1, "Try the migration"), toolEvent(2, "Bash", "migrate up", false, "boom")}}
	recipe := NewSessionTrajectories(TrajectoryOptions{IncludeFailed: true})

	// Act
	examples, _ := collect(t, recipe, src, events)
	registered, err := Registry().Get(sessionTrajectoriesName)

	// Assert
	if len(examples) != 1 || examples[0].Variant != trajectoryFailedSet || examples[0].Meta[metaSet] != trajectoryFailedSet {
		t.Fatalf("examples = %+v", examples)
	}
	if err != nil || registered.(sessionTrajectories).includeFailed {
		t.Errorf("the registry default must skip failed sessions (err %v)", err)
	}
	if !strings.Contains(strings.Join(recipe.Info().Limits, "\n"), "sharegpt") {
		t.Error("the card does not say that sharegpt cannot tell failed sessions apart")
	}
	if !strings.Contains(strings.Join(registered.Info().Limits, "\n"), SkipOutcomeFailed) {
		t.Error("the default card does not say failed sessions are skipped")
	}
}

func TestSessionTrajectoriesWithoutEventReader(t *testing.T) {
	examples, skips := collect(t, sessionTrajectories{}, oneFullSession(), nil)
	if len(examples) != 0 {
		t.Fatalf("examples = %+v", examples)
	}
	assertSkips(t, skips, map[string]int{SkipEventsUnavailable: 1})
}

func TestSessionTrajectoriesMergeShortPrompts(t *testing.T) {
	cases := map[string]struct {
		events []domain.SessionEvent
		want   []domain.DatasetMessage
	}{
		"mid-session": {
			events: []domain.SessionEvent{
				promptEvent(1, "Add the queue"), unreportedTool(2, "Edit", "a.go"),
				promptEvent(3, "ok"), unreportedTool(4, "Edit", "b.go"),
				promptEvent(5, "Now write tests"), unreportedTool(6, "Edit", "c_test.go"),
			},
			want: []domain.DatasetMessage{
				{Role: "user", Content: "Add the queue"},
				{Role: "assistant", Content: "[tool] Edit: a.go\n[tool] Edit: b.go"},
				{Role: "user", Content: "ok\n\nNow write tests"},
				{Role: "assistant", Content: "[tool] Edit: c_test.go"},
			},
		},
		"last": {
			events: []domain.SessionEvent{
				promptEvent(1, "Add the queue"), unreportedTool(2, "Edit", "a.go"),
				promptEvent(3, "да"), unreportedTool(4, "Edit", "b.go"),
			},
			want: []domain.DatasetMessage{
				{Role: "user", Content: "Add the queue\n\nда"},
				{Role: "assistant", Content: "[tool] Edit: a.go\n[tool] Edit: b.go"},
			},
		},
		"first": {
			events: []domain.SessionEvent{
				promptEvent(1, "go"), unreportedTool(2, "Edit", "a.go"),
				promptEvent(3, "Now write tests"), unreportedTool(4, "Edit", "b_test.go"),
			},
			want: []domain.DatasetMessage{
				{Role: "user", Content: "go\n\nNow write tests"},
				{Role: "assistant", Content: "[tool] Edit: a.go\n[tool] Edit: b_test.go"},
			},
		},
		"first with a reported result is dropped": {
			events: []domain.SessionEvent{
				promptEvent(1, "ok"), toolEvent(2, "Read", "a.go", false, "no such file"),
				promptEvent(3, "Now write tests"), toolEvent(4, "Edit", "b_test.go", true, ""),
			},
			want: []domain.DatasetMessage{
				{Role: "user", Content: "Now write tests"},
				{Role: "assistant", Content: "[tool] Edit: b_test.go"},
			},
		},
		"last with a reported result": {
			events: []domain.SessionEvent{
				promptEvent(1, "Add the queue"), toolEvent(2, "Edit", "a.go", true, ""),
				promptEvent(3, "да"), toolEvent(4, "Edit", "b.go", true, ""),
			},
			want: []domain.DatasetMessage{
				{Role: "user", Content: "Add the queue\n\nда"},
				{Role: "assistant", Content: "[tool] Edit: a.go\n[tool] Edit: b.go"},
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			out, res := fullBuild(t, oneFullSession(), sessionTrajectories{}, dataset.BuildOptions{Events: fakeEvents{"ses-1": c.events}})

			// Assert: the core accepts it (no too_short) and the turns merged.
			if res.Manifest.Counts.Examples != 1 {
				t.Fatalf("counts = %+v", res.Manifest.Counts)
			}
			examples, _ := collect(t, sessionTrajectories{}, oneFullSession(), fakeEvents{"ses-1": c.events})
			if fmt.Sprint(examples[0].Messages) != fmt.Sprint(c.want) {
				t.Errorf("messages =\n%q\nwant\n%q", examples[0].Messages, c.want)
			}
			_ = out
		})
	}
}

// TestSessionTrajectoriesObservationFollowsItsCall: over several shapes with
// short prompts, every observation appears after the assistant turn that
// holds its call (tool names are unique per shape), and the transcript
// starts on a user turn that is not only observations.
func TestSessionTrajectoriesObservationFollowsItsCall(t *testing.T) {
	ok := func(minute int, tool string) domain.SessionEvent { return toolEvent(minute, tool, "x", true, "") }
	bad := func(minute int, tool string) domain.SessionEvent { return toolEvent(minute, tool, "x", false, "boom") }
	shapes := map[string][]domain.SessionEvent{
		"ok,T,go,T":   {promptEvent(1, "ok"), ok(2, "T1"), promptEvent(3, "go"), ok(4, "T2")},
		"ok,T,real,T": {promptEvent(1, "ok"), bad(2, "T1"), promptEvent(3, "next real prompt"), ok(4, "T2")},
		"real,T,ok,T,real,T": {promptEvent(1, "first real prompt"), ok(2, "T1"), promptEvent(3, "ok"), bad(4, "T2"),
			promptEvent(5, "third real prompt"), ok(6, "T3")},
		"real,T,real,T,ok,T": {promptEvent(1, "first real prompt"), ok(2, "T1"), promptEvent(3, "second real prompt"), ok(4, "T2"),
			promptEvent(5, "ok"), bad(6, "T3")},
		"ok,T,ok,T,real,T,ok,T": {promptEvent(1, "ok"), ok(2, "T1"), promptEvent(3, "да"), bad(4, "T2"),
			promptEvent(5, "a real prompt"), ok(6, "T3"), promptEvent(7, "ok"), ok(8, "T4")},
	}
	for name, events := range shapes {
		t.Run(name, func(t *testing.T) {
			// Act
			examples, _ := collect(t, sessionTrajectories{}, oneFullSession(), fakeEvents{"ses-1": events})

			// Assert
			if len(examples) == 0 {
				return // skipped as empty_transcript: nothing to misorder
			}
			messages := examples[0].Messages
			if len(prompts(strings.Split(messages[0].Content, "\n"))) == 0 {
				t.Errorf("the transcript starts with observations only: %q", messages[0].Content)
			}
			if messages[len(messages)-1].Role != domain.DatasetRoleAssistant {
				t.Errorf("the transcript ends on %s", messages[len(messages)-1].Role)
			}
			called := map[string]bool{}
			for _, m := range messages {
				for _, line := range strings.Split(m.Content, "\n") {
					if rest, found := strings.CutPrefix(line, markerObservation+" "); found {
						tool, _, _ := strings.Cut(rest, " ")
						if !called[tool] {
							t.Errorf("observation %q comes before the turn that calls %s: %q", line, tool, messages)
						}
					}
				}
				if m.Role == domain.DatasetRoleAssistant {
					for _, line := range strings.Split(m.Content, "\n") {
						tool, _, _ := strings.Cut(strings.TrimPrefix(line, markerTool+" "), ":")
						called[tool] = true
					}
				}
			}
		})
	}
}

func TestSessionTrajectoriesOnlyShortPromptIsSkipped(t *testing.T) {
	events := fakeEvents{"ses-1": {promptEvent(1, "ok"), toolEvent(2, "Edit", "a.go", true, "")}}
	examples, skips := collect(t, sessionTrajectories{}, oneFullSession(), events)
	if len(examples) != 0 {
		t.Fatalf("examples = %+v", examples)
	}
	assertSkips(t, skips, map[string]int{SkipEmptyTranscript: 1})
}

func TestSessionTrajectoriesLeaveOutBrainMemoryCalls(t *testing.T) {
	// Arrange
	events := fakeEvents{"ses-1": {
		promptEvent(1, "Reflect on the session"),
		toolEvent(2, "Bash", "brain reflect submit <<'JSON'\n{\"takeaways\":[\"Use a temp dir\"]}\nJSON", true, ""),
		promptEvent(3, "Then fix the queue"),
		toolEvent(4, "mcp__lv24-brain__brain_note", "", true, ""),
		toolEvent(5, "Edit", "internal/queue/store.go", true, ""),
	}}

	// Act
	examples, _ := collect(t, sessionTrajectories{}, oneFullSession(), events)

	// Assert
	want := []domain.DatasetMessage{
		{Role: "user", Content: "Reflect on the session\n\nThen fix the queue"},
		{Role: "assistant", Content: "[tool] Edit: internal/queue/store.go"},
	}
	if len(examples) != 1 || fmt.Sprint(examples[0].Messages) != fmt.Sprint(want) {
		t.Fatalf("examples = %+v", examples)
	}
}

func TestSessionTrajectoriesCutsNeverLeavePartOfASecret(t *testing.T) {
	budgets := map[string]func(secret string) []domain.SessionEvent{
		"tool target": func(secret string) []domain.SessionEvent {
			start := trajectoryTargetRunes - len([]rune(markerCut)) - 5
			return []domain.SessionEvent{promptEvent(1, "Run the deploy"), toolEvent(2, "Bash", straddle(start, secret), true, "")}
		},
		"tool output": func(secret string) []domain.SessionEvent {
			start := trajectoryOutputRunes - len([]rune(markerCut)) - 5
			return []domain.SessionEvent{promptEvent(1, "Run the deploy"), toolEvent(2, "Bash", "deploy", false, straddle(start, secret)),
				promptEvent(3, "Try again"), toolEvent(4, "Bash", "deploy", true, "")}
		},
		"turn": func(secret string) []domain.SessionEvent {
			start := trajectoryTurnRunes - len([]rune(markerCut)) - 5
			return []domain.SessionEvent{promptEvent(1, straddle(start, secret)), toolEvent(2, "Bash", "deploy", true, "")}
		},
	}
	for budget, events := range budgets {
		for name, secret := range straddleSecrets() {
			t.Run(budget+"/"+name, func(t *testing.T) {
				// Act
				out, res := fullBuild(t, oneFullSession(), sessionTrajectories{}, dataset.BuildOptions{Events: fakeEvents{"ses-1": events(secret)}})

				// Assert
				if res.Manifest.Counts.Examples != 1 {
					t.Fatalf("counts = %+v", res.Manifest.Counts)
				}
				if !strings.Contains(out.data(), strings.TrimSpace(markerCut)) {
					t.Error("the budget did not cut")
				}
				assertNoSecretPart(t, out.data())
			})
		}
	}
}

// TestSessionRecipesNeverWriteTheNativeID: the harness session id is a split
// key only; no file of any session recipe holds it.
func TestSessionRecipesNeverWriteTheNativeID(t *testing.T) {
	src, events := splitFixture()
	for _, r := range []dataset.Recipe{handoffSummarisation{}, sessionTrajectories{}, takeawaysSFT{}} {
		out, res := fullBuild(t, src, r, dataset.BuildOptions{Events: events, ValidationPercent: 50, KeepRejected: true})
		if res.Manifest.Counts.Examples != 1 {
			t.Fatalf("%s: counts = %+v", r.Name(), res.Manifest.Counts)
		}
		if strings.Contains(out.all(), "native-1") {
			t.Errorf("%s wrote the native session id", r.Name())
		}
	}
}

func TestSessionTrajectoriesBudgets(t *testing.T) {
	cases := map[string]struct {
		events    func() []domain.SessionEvent
		wantTurns int
		check     func(t *testing.T, messages []domain.DatasetMessage)
	}{
		"turn count": {
			events: func() []domain.SessionEvent {
				var log []domain.SessionEvent
				for i := range 200 {
					log = append(log, promptEvent(2*i, fmt.Sprintf("prompt %03d", i)), toolEvent(2*i+1, "Bash", fmt.Sprintf("step %03d", i), true, ""))
				}
				return log
			},
			wantTurns: trajectoryMaxMessages,
		},
		"turn runes": {
			events: func() []domain.SessionEvent {
				return []domain.SessionEvent{promptEvent(0, strings.Repeat("yy ", trajectoryTurnRunes/3+200)), toolEvent(1, "Bash", "make", true, "")}
			},
			wantTurns: 2,
			check: func(t *testing.T, messages []domain.DatasetMessage) {
				if n := len([]rune(messages[0].Content)); n > trajectoryTurnRunes || n < trajectoryTurnRunes-3 || !strings.HasSuffix(messages[0].Content, markerCut) {
					t.Errorf("first turn has %d runes, want at most %d ending with the marker", n, trajectoryTurnRunes)
				}
			},
		},
		"total runes": {
			events: func() []domain.SessionEvent {
				var log []domain.SessionEvent
				for i := range 20 {
					log = append(log, promptEvent(2*i, strings.Repeat(string(rune('a'+i)), 6000)), toolEvent(2*i+1, "Bash", "make", true, ""))
				}
				return log
			},
			wantTurns: 32,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			examples, _ := collect(t, sessionTrajectories{}, oneFullSession(), fakeEvents{"ses-1": c.events()})

			// Assert
			if len(examples) != 1 {
				t.Fatalf("examples = %d", len(examples))
			}
			messages := examples[0].Messages
			total := 0
			for _, m := range messages {
				total += len([]rune(m.Content))
			}
			if len(messages) != c.wantTurns || total > trajectoryMaxRunes || messages[len(messages)-1].Role != domain.DatasetRoleAssistant {
				t.Errorf("turns = %d (want %d), runes = %d, last = %s", len(messages), c.wantTurns, total, messages[len(messages)-1].Role)
			}
			if examples[0].Meta[metaTruncated] != "true" {
				t.Error("meta.truncated is not set")
			}
			if c.check != nil {
				c.check(t, messages)
			}
		})
	}
}

// splitFixture is one session with a handoff, a trajectory and a takeaway
// born in it; its group holds no other session.
func splitFixture() (*fakeSource, fakeEvents) {
	src := newSource("alpha")
	s := session("alpha", "ses-1", "native-1", domain.CaptureFull, domain.SessionOutcomeSuccess)
	s.Counters.Prompts = 1
	src.sessions = []domain.Session{s}
	src.handoffs = []domain.Handoff{handoff("alpha", "hnd-1", "native-1", "Moved the queue to SQLite.", "Add retention", baseTime)}
	src.takeaways = []domain.Takeaway{withSession(positiveTakeaway("alpha", "tk-1", "Running the queue tests", "Use a temp dir"), "native-1")}
	events := fakeEvents{"ses-1": {promptEvent(1, "Move the queue to SQLite"), toolEvent(2, "Edit", "internal/queue/store.go", true, "")}}
	return src, events
}

func TestSessionTrajectoriesScrubStrictAndConsent(t *testing.T) {
	// Arrange
	src := newSource("alpha", "corp")
	src.sessions = []domain.Session{
		session("alpha", "ses-1", "native-1", domain.CaptureFull, domain.SessionOutcomeSuccess),
		session("corp", "ses-corp", "native-corp", domain.CaptureFull, domain.SessionOutcomeSuccess),
	}
	events := fakeEvents{
		"ses-1": {
			promptEvent(1, "Send the build report to "+plantedEmail),
			toolEvent(2, "Edit", plantedHome+`\report.go`, true, ""),
			promptEvent(3, "Push it"),
			toolEvent(4, "Bash", "git push", false, "auth failed for "+plantedToken),
			promptEvent(5, "Try once more"),
			toolEvent(6, "Bash", "git push", true, ""),
		},
		"ses-corp": {promptEvent(1, "Corporate prompt text"), toolEvent(2, "Bash", "corp-tool", true, "")},
	}
	consent := dataset.AllowProjects("test", "alpha")

	// Act
	out, res := fullBuild(t, src, sessionTrajectories{}, dataset.BuildOptions{Consent: consent, Events: events})
	strictOut, strictRes := fullBuild(t, src, sessionTrajectories{}, dataset.BuildOptions{Consent: consent, Events: events, Scrub: scrub.Options{Strict: true}})

	// Assert
	assertScrubbed(t, out)
	if strings.Contains(out.data(), plantedToken) || !strings.Contains(out.data(), "<SECRET_") {
		t.Errorf("the token survived: %s", out.data())
	}
	if strings.Contains(out.data(), "Corporate") || res.Manifest.Counts.Examples != 1 {
		t.Errorf("an unconsented session leaked: %s", out.data())
	}
	if strictRes.Manifest.Counts.Examples != 0 || strictRes.Manifest.Counts.RejectedByRule[dataset.RuleScrubRefused] != 1 ||
		strings.Contains(strictOut.data(), "Try once more") {
		t.Errorf("strict mode kept part of the session: %+v %s", strictRes.Manifest.Counts, strictOut.data())
	}
}

func TestSessionTrajectoriesIsDeterministic(t *testing.T) {
	src := newSource("alpha", "beta")
	events := fakeEvents{}
	for i := range 20 {
		p := []string{"alpha", "beta"}[i%2]
		id, native := fmt.Sprintf("ses-%02d", i), fmt.Sprintf("native-%02d", i)
		outcome := []domain.SessionOutcome{domain.SessionOutcomeSuccess, domain.SessionOutcomePartial, domain.SessionOutcomeFailed}[i%3]
		src.sessions = append(src.sessions, session(p, id, native, domain.CaptureFull, outcome))
		src.takeaways = append(src.takeaways, withSession(positiveTakeaway(p, fmt.Sprintf("tk-%02d", i), phrase(uint64(i)*5+1, 6), phrase(uint64(i)*5+2, 6)), native))
		events[id] = []domain.SessionEvent{promptEvent(1, phrase(uint64(i)*5+3, 8)), toolEvent(2, "Bash", phrase(uint64(i)*5+4, 3), i%2 == 0, "exit 1")}
	}
	assertDeterministic(t, src, sessionTrajectories{}, dataset.BuildOptions{Events: events})
}

// TestSessionExamplesShareTheSplit: the handoff, the trajectory and a
// takeaway born in one session land in the same split for every seed. This
// holds only because the session's group contains no other session.
func TestSessionExamplesShareTheSplit(t *testing.T) {
	// Arrange
	src, events := splitFixture()
	recipes := []dataset.Recipe{handoffSummarisation{}, sessionTrajectories{}, takeawaysSFT{}}
	seen := map[string]bool{}

	for seed := int64(1); seed <= 24; seed++ {
		// Act
		splits := map[string]bool{}
		for _, r := range recipes {
			out, _ := fullBuild(t, src, r, dataset.BuildOptions{Events: events, Seed: seed, ValidationPercent: 50})
			split := splitOf(out)
			if split == "" {
				t.Fatalf("seed %d: recipe %s wrote no single example", seed, r.Name())
			}
			splits[split] = true
			seen[split] = true
		}

		// Assert
		if len(splits) != 1 {
			t.Errorf("seed %d: the session's examples straddle the split: %v", seed, splits)
		}
	}
	if !seen["train"] || !seen["validation"] {
		t.Errorf("24 seeds never used both splits: %v", seen)
	}
}

func TestSessionTrajectoriesScalesLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src := newSource("alpha", "beta")
		events := fakeEvents{}
		for i := range n {
			p := src.projects[i%2].ID
			id := fmt.Sprintf("ses-%05d", i)
			src.sessions = append(src.sessions, session(p, id, fmt.Sprintf("native-%05d", i), domain.CaptureFull, domain.SessionOutcomeSuccess))
			events[id] = []domain.SessionEvent{promptEvent(1, phrase(uint64(i)*3+1, 10)), toolEvent(2, "Bash", phrase(uint64(i)*3+2, 4), true, "")}
		}
		_, res := fullBuild(t, src, sessionTrajectories{}, dataset.BuildOptions{Events: events, ValidationPercent: 10})
		if res.Manifest.Counts.Candidates != n {
			t.Errorf("candidates = %d, want %d", res.Manifest.Counts.Candidates, n)
		}
	})
}
