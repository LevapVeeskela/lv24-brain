package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var reflectClock = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

const reflectMachine = "01jdxk2m3n4p5q6r7s8t9v0w3z"

// reflectFixture is an App over a real fsstore in a temp dir with project
// demo, sessions and takeaways, and an injected clock.
type reflectFixture struct {
	app     *App
	store   *fsstore.Store
	dataDir string
	now     time.Time
	attempt string
}

func newReflectFixture(t *testing.T, configure func(*config.BrainConfig)) *reflectFixture {
	t.Helper()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	f := &reflectFixture{store: store, dataDir: dataDir, now: reflectClock}
	if err := store.PutProject(context.Background(), domain.Project{ID: "demo", Name: "Demo",
		Kind: domain.ProjectKindOther, CreatedAt: reflectClock.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	if configure != nil {
		configure(&cfg)
	}
	f.app = New(cfg, Dependencies{Store: store, Sessions: store, Takeaways: store,
		Now: func() time.Time { return f.now }})
	attempt, err := f.app.Attempt(context.Background(), AttemptInput{ProjectID: "demo",
		Title: "Parallel Postgres integration tests", Hypothesis: "Packages are independent",
		Result: "Tests failed with shared-database deadlocks", Reason: "All packages use one database"})
	if err != nil {
		t.Fatal(err)
	}
	f.attempt = attempt.Attempt.ID
	return f
}

// session creates an open claude session record for the native id started
// at startedAt and returns its brain session id.
func (f *reflectFixture) session(t *testing.T, native string, startedAt time.Time) string {
	t.Helper()
	return f.sessionOf(t, "claude", native, startedAt, time.Time{})
}

// sessionOf creates a session record of harness; a non-zero endedAt closes it.
func (f *reflectFixture) sessionOf(t *testing.T, harness, native string, startedAt, endedAt time.Time) string {
	t.Helper()
	ctx := context.Background()
	stored, _, err := f.store.CreateSession(ctx, domain.Session{ProjectID: "demo",
		Harness: harness, NativeID: native, Machine: "test-host", MachineID: reflectMachine,
		StartedAt: startedAt, Capture: domain.CaptureMetadata})
	if err != nil {
		t.Fatal(err)
	}
	if endedAt.IsZero() {
		return stored.ID
	}
	_, err = f.store.MutateSession(ctx, "demo", stored.ID, time.Time{}, func(s *domain.Session) error {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, endedAt, domain.SessionEndExit
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return stored.ID
}

// reflectMachineOf is this machine in the fixture: the machine of every
// session record sessionOf creates.
func reflectMachineOf(string) (domain.Machine, error) {
	return domain.Machine{ID: reflectMachine, Name: "test-host"}, nil
}

// reflectRef names a session of project demo on the fixture machine, the
// one ref a surface passes to prepare, due, submit and feedback.
func reflectRef(sessionID, harness string) ReflectionSessionRef {
	return ReflectionSessionRef{ProjectID: "demo", SessionID: sessionID, Harness: harness, Machine: reflectMachineOf}
}

// submitErr submits with explicit options and returns the call error. An
// empty project, harness or machine is the fixture's.
func (f *reflectFixture) submitErr(opts ReflectSubmitOptions) (ReflectSubmitResult, error) {
	if opts.ProjectID == "" {
		opts.ProjectID = "demo"
	}
	if opts.Harness == "" {
		opts.Harness = "claude"
	}
	if opts.Machine == nil {
		opts.Machine = reflectMachineOf
	}
	return f.app.SubmitReflection(context.Background(), opts)
}

func reflectCallCode(err error) ReflectRefusalCode {
	var callErr *ReflectCallError
	if errors.As(err, &callErr) {
		return callErr.Code
	}
	return ""
}

func (f *reflectFixture) submit(t *testing.T, native string, items ...TakeawaySubmission) ReflectSubmitResult {
	t.Helper()
	result, err := f.app.SubmitReflection(context.Background(), ReflectSubmitOptions{
		ReflectionSessionRef: reflectRef(native, "claude"), Outcome: domain.SessionOutcomeSuccess,
		OutcomeNote: "Tests are green", Takeaways: items})
	if err != nil {
		t.Fatalf("SubmitReflection: %v", err)
	}
	if len(result.Items) != len(items) {
		t.Fatalf("results = %d, want %d", len(result.Items), len(items))
	}
	return result
}

func (f *reflectFixture) takeaways(t *testing.T) []domain.Takeaway {
	t.Helper()
	list, problems, err := f.store.ListTakeaways(context.Background(), ports.TakeawayFilter{})
	if err != nil || len(problems) != 0 {
		t.Fatalf("ListTakeaways: %v, problems %v", err, problems)
	}
	return list
}

func (f *reflectFixture) get(t *testing.T, id string) domain.Takeaway {
	t.Helper()
	takeaway, err := f.store.GetTakeaway(context.Background(), "", id)
	if err != nil {
		t.Fatal(err)
	}
	return takeaway
}

func (f *reflectFixture) item(polarity domain.TakeawayPolarity, trigger, recommendation string) TakeawaySubmission {
	return TakeawaySubmission{Polarity: polarity, Category: domain.TakeawayTooling, Trigger: trigger,
		Recommendation: recommendation, Confidence: 0.8, Body: "The packages deadlocked on one database.",
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceAttempt, ID: f.attempt}}}
}

func wantStatus(t *testing.T, got ReflectItemResult, status ReflectItemStatus) {
	t.Helper()
	if got.Status != status {
		t.Fatalf("item = %+v, want %s", got, status)
	}
}

func wantRefused(t *testing.T, got ReflectItemResult, code ReflectRefusalCode) {
	t.Helper()
	if got.Status != ReflectItemRefused || got.Code != code || got.ID != "" {
		t.Fatalf("item = %+v, want refused %s", got, code)
	}
}

// Acceptance 1: two takeaways become two proposed, valid files with
// resolvable evidence, and the outcome is stored on the session.
func TestSubmitReflectionCreatesProposedTakeaways(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.session(t, "n1", reflectClock.Add(-time.Hour))
	second := TakeawaySubmission{Polarity: domain.TakeawayPositive, Category: domain.TakeawayVerification,
		Trigger: "Before tagging a release of the engine", Recommendation: "Bump the Python package version first",
		Confidence: 0.6, Evidence: []domain.TakeawayEvidence{
			{Kind: domain.TakeawayEvidenceSession, ID: sessionID}, {Kind: domain.TakeawayEvidenceCommit, ID: "DEF5678"}}}
	// Act
	result := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice), second)
	// Assert
	wantStatus(t, result.Items[0], ReflectItemCreated)
	wantStatus(t, result.Items[1], ReflectItemCreated)
	if result.SessionID != sessionID || !result.OutcomeStored || result.Outcome != domain.SessionOutcomeSuccess {
		t.Fatalf("result = %+v", result)
	}
	for _, item := range result.Items {
		stored := f.get(t, item.ID)
		if stored.Status != domain.TakeawayProposed || stored.Reviewed || stored.Session != sessionID ||
			stored.Harness != "claude" || stored.Seen != 1 || stored.ProjectID != "demo" {
			t.Errorf("stored = %+v", stored)
		}
		if err := stored.Validate(); err != nil {
			t.Errorf("stored takeaway does not validate: %v", err)
		}
	}
	if got := f.get(t, result.Items[1].ID).Evidence; len(got) != 2 || got[0].ID != "def5678" {
		t.Errorf("evidence = %+v", got)
	}
	session, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil || session.Outcome != "success" || session.OutcomeNote != "Tests are green" {
		t.Errorf("session = %+v, %v", session, err)
	}
}

// Acceptance 2: a paraphrase in a later session reinforces, no new file.
func TestSubmitReflectionParaphraseReinforces(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock.Add(-time.Hour))
	second := f.session(t, "n2", reflectClock)
	first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Act
	f.now = f.now.Add(time.Hour)
	result := f.submit(t, "n2", f.item(domain.TakeawayNegative, pgTrigger,
		"Run them with -p 1 since the packages share one database"))
	// Assert
	wantStatus(t, result.Items[0], ReflectItemReinforced)
	if result.Items[0].ID != first.Items[0].ID || len(f.takeaways(t)) != 1 {
		t.Fatalf("reinforced %q, files %d", result.Items[0].ID, len(f.takeaways(t)))
	}
	stored := f.get(t, first.Items[0].ID)
	if stored.Seen != 2 || len(stored.ReinforcedBy) != 1 || stored.ReinforcedBy[0] != second {
		t.Errorf("stored = %+v", stored)
	}
}

// Acceptance 3 plus the per-item refusals: each item is independent.
func TestSubmitReflectionRefusesWithStableCodes(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, func(cfg *config.BrainConfig) {
		limit := 10
		cfg.Reflection.MaxPerSession = &limit
	})
	f.session(t, "n1", reflectClock)
	noEvidence := f.item(domain.TakeawayNegative, "Running the linter on generated files", "Exclude the generated directory from the linter run")
	noEvidence.Evidence = nil
	badPolarity := f.item("sideways", "Running the linter on generated files", "Exclude the generated directory from the linter run")
	hidden := f.item(domain.TakeawayNegative, "Running the linter​ on generated files", "Exclude the generated directory from the linter run")
	missing := f.item(domain.TakeawayNegative, "Running the linter on generated files", "Exclude the generated directory from the linter run")
	missing.Evidence = []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceDecision,
		ID: "decision-2026-12-06-missing-01jd0000000000000000000009"}}
	wrongKind := f.item(domain.TakeawayNegative, "Running the linter on generated files", "Exclude the generated directory from the linter run")
	wrongKind.Evidence = []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceNote, ID: "note-" + strings.TrimPrefix(f.attempt, "attempt-")}}
	missingSession := f.item(domain.TakeawayNegative, "Running the linter on generated files", "Exclude the generated directory from the linter run")
	missingSession.Evidence = []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceSession, ID: "ses-2026-12-06-claude-0123456789abcdef"}}
	shortCommit := f.item(domain.TakeawayNegative, "Running the linter on generated files", "Exclude the generated directory from the linter run")
	shortCommit.Evidence = []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "abc12"}}
	good := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	// Act
	result := f.submit(t, "n1", noEvidence, badPolarity, hidden, missing, wrongKind, missingSession, shortCommit, good)
	// Assert
	wantRefused(t, result.Items[0], ReflectRefusalCode(domain.TakeawayCodeMissingEvidence))
	wantRefused(t, result.Items[1], ReflectRefusalCode(domain.TakeawayCodeUnknownPolarity))
	wantRefused(t, result.Items[2], ReflectRefusalCode(domain.TakeawayCodeInvalidTrigger))
	wantRefused(t, result.Items[3], ReflectCodeEvidenceNotFound)
	wantRefused(t, result.Items[4], ReflectCodeEvidenceNotFound)
	wantRefused(t, result.Items[5], ReflectCodeEvidenceNotFound)
	wantRefused(t, result.Items[6], ReflectRefusalCode(domain.TakeawayCodeInvalidEvidence))
	wantStatus(t, result.Items[7], ReflectItemCreated)
	if got := len(f.takeaways(t)); got != 1 {
		t.Errorf("files = %d, want 1", got)
	}
}

func TestSubmitReflectionCapPerCallAndPerSession(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, func(cfg *config.BrainConfig) {
		limit := 2
		cfg.Reflection.MaxPerSession = &limit
	})
	f.session(t, "n1", reflectClock)
	a := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	b := f.item(domain.TakeawayPositive, "Editing the generated SVG diagrams by hand", "Regenerate them from the mmd sources with the diagram tool")
	c := f.item(domain.TakeawayPositive, "Building the Windows launcher binary", "Use the windowsgui linker flag so no console window flashes")
	// Act
	first := f.submit(t, "n1", a, b, c)
	again := f.submit(t, "n1", c)
	repeat := f.submit(t, "n1", a, b)
	// Assert
	wantStatus(t, first.Items[0], ReflectItemCreated)
	wantStatus(t, first.Items[1], ReflectItemCreated)
	wantRefused(t, first.Items[2], ReflectCodeOverLimit)
	wantRefused(t, again.Items[0], ReflectCodeOverLimit)
	wantStatus(t, repeat.Items[0], ReflectItemReinforced)
	wantStatus(t, repeat.Items[1], ReflectItemReinforced)
	if got := len(f.takeaways(t)); got != 2 {
		t.Errorf("files = %d, want 2", got)
	}
}

func TestSubmitReflectionGlobalScopeIsItsOwnDedupKey(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	f.session(t, "n2", reflectClock)
	global := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	global.Scope = domain.TakeawayScopeGlobal
	first := f.submit(t, "n1", global)
	// Act
	again := f.submit(t, "n2", global, f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Assert
	wantStatus(t, first.Items[0], ReflectItemCreated)
	if stored := f.get(t, first.Items[0].ID); stored.ProjectID != "" || stored.Scope != domain.TakeawayScopeGlobal {
		t.Fatalf("global takeaway = %+v", stored)
	}
	wantStatus(t, again.Items[0], ReflectItemReinforced)
	wantStatus(t, again.Items[1], ReflectItemCreated)
	if again.Items[0].ID != first.Items[0].ID || again.Items[1].ID == first.Items[0].ID {
		t.Errorf("items = %+v", again.Items)
	}
}

func TestSubmitReflectionReinforceRetriesOnRevisionConflict(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	f.session(t, "n2", reflectClock)
	first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	racing := &racingTakeawayStore{TakeawayStore: f.store, races: 1}
	f.app.deps.Takeaways = racing
	// Act
	result := f.submit(t, "n2", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Assert
	wantStatus(t, result.Items[0], ReflectItemReinforced)
	stored := f.get(t, first.Items[0].ID)
	if racing.calls != 2 || stored.Seen != 2 || stored.Helpful.Up != 1 {
		t.Fatalf("calls = %d, stored = %+v", racing.calls, stored)
	}
}

func TestSubmitReflectionZeroItemsStoresOutcome(t *testing.T) {
	f := newReflectFixture(t, nil)
	sessionID := f.session(t, "n1", reflectClock)
	result := f.submit(t, "n1")
	if !result.OutcomeStored || result.SessionID != sessionID {
		t.Fatalf("result = %+v", result)
	}
}

func TestSubmitReflectionIdempotentResubmit(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	before := f.get(t, first.Items[0].ID)
	// Act
	f.now = f.now.Add(time.Hour)
	again := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Assert
	wantStatus(t, again.Items[0], ReflectItemReinforced)
	after := f.get(t, first.Items[0].ID)
	if again.Items[0].ID != before.ID || after.Seen != 1 || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("after resubmit = %+v (before %+v)", after, before)
	}
}

func TestSubmitReflectionTwoMatchingItemsInOneSubmit(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.session(t, "n1", reflectClock)
	a := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	b := f.item(domain.TakeawayNegative, pgTrigger, "Run them with -p 1 since the packages share one database")
	b.Evidence = append(b.Evidence, domain.TakeawayEvidence{Kind: domain.TakeawayEvidenceSession, ID: sessionID})
	// Act
	result := f.submit(t, "n1", a, b)
	// Assert
	wantStatus(t, result.Items[0], ReflectItemCreated)
	wantStatus(t, result.Items[1], ReflectItemReinforced)
	if result.Items[1].ID != result.Items[0].ID || len(f.takeaways(t)) != 1 {
		t.Fatalf("items = %+v, files %d", result.Items, len(f.takeaways(t)))
	}
	stored := f.get(t, result.Items[0].ID)
	if stored.Seen != 1 || len(stored.Evidence) != 2 {
		t.Errorf("stored = %+v", stored)
	}
}

func setTakeawayStatus(t *testing.T, f *reflectFixture, id string, statuses ...domain.TakeawayStatus) {
	t.Helper()
	for _, status := range statuses {
		_, err := f.store.MutateTakeaway(context.Background(), "demo", id, time.Time{}, func(tk *domain.Takeaway) error {
			next, err := domain.ApplyTakeawayTransition(*tk, status, domain.TakeawayReviewerHuman, f.now)
			*tk = next
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestSubmitReflectionMatchesRejected(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	f.session(t, "n2", reflectClock)
	first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	setTakeawayStatus(t, f, first.Items[0].ID, domain.TakeawayRejected)
	// Act
	result := f.submit(t, "n2", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Assert
	wantRefused(t, result.Items[0], ReflectCodeMatchesRejected)
	if got := len(f.takeaways(t)); got != 1 {
		t.Errorf("files = %d, want 1", got)
	}
}

func TestSubmitReflectionRetiredIsNotACandidate(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	f.session(t, "n2", reflectClock)
	first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	setTakeawayStatus(t, f, first.Items[0].ID, domain.TakeawayAccepted, domain.TakeawayRetired)
	// Act
	result := f.submit(t, "n2", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Assert
	wantStatus(t, result.Items[0], ReflectItemCreated)
	if result.Items[0].ID == first.Items[0].ID || len(f.takeaways(t)) != 2 {
		t.Fatalf("items = %+v", result.Items)
	}
}

func TestSubmitReflectionCJKAndShortTexts(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	f.session(t, "n2", reflectClock)
	cjk := f.item(domain.TakeawayNegative, "并行运行集成测试的时候", "使用单个进程运行所有的测试包")
	short := f.item(domain.TakeawayNegative, "Flaky tests", "Rerun them once")
	first := f.submit(t, "n1", cjk, short)
	// Act
	near := f.submit(t, "n2", f.item(domain.TakeawayNegative, "并行运行集成测试的时候", "使用单个进程运行全部的测试包"),
		f.item(domain.TakeawayNegative, "Flaky tests", "Rerun them twice"))
	exact := f.submit(t, "n2", f.item(domain.TakeawayNegative, "并行运行集成测试的时候。", "使用单个进程运行所有的测试包"),
		f.item(domain.TakeawayNegative, "flaky tests.", "Rerun them, once"))
	// Assert
	wantStatus(t, near.Items[0], ReflectItemCreated)
	wantStatus(t, near.Items[1], ReflectItemCreated)
	wantStatus(t, exact.Items[0], ReflectItemReinforced)
	wantStatus(t, exact.Items[1], ReflectItemReinforced)
	if exact.Items[0].ID != first.Items[0].ID || exact.Items[1].ID != first.Items[1].ID {
		t.Errorf("exact matches reinforced %+v, want %+v", exact.Items, first.Items)
	}
}

func TestSubmitReflectionAutoAccept(t *testing.T) {
	day1 := time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		seen       int
		quarantine bool
		want       domain.TakeawayStatus
	}{
		{name: "on", seen: 2, want: domain.TakeawayAccepted},
		{name: "off", seen: 0, want: domain.TakeawayProposed},
		{name: "quarantine blocks", seen: 2, quarantine: true, want: domain.TakeawayProposed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newReflectFixture(t, func(cfg *config.BrainConfig) {
				seen := tc.seen
				cfg.Reflection.AutoAcceptSeen = &seen
				cfg.Security.QuarantineAgent = tc.quarantine
			})
			f.session(t, "n1", day1)
			f.session(t, "n2", day1.Add(time.Hour))    // day 2, 00:00
			f.session(t, "n3", day1.Add(25*time.Hour)) // day 3, 00:00
			first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
			second := f.submit(t, "n2", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
			if got := f.get(t, second.Items[0].ID).Status; got != domain.TakeawayProposed {
				t.Fatalf("after two sessions one day apart: %s", got)
			}
			// Act
			f.submit(t, "n3", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
			// Assert
			stored := f.get(t, first.Items[0].ID)
			if stored.Status != tc.want || stored.Reviewed || stored.Seen != 3 {
				t.Fatalf("stored = %+v, want %s", stored, tc.want)
			}
			if tc.want == domain.TakeawayAccepted && stored.Trust != domain.TrustInferred {
				t.Errorf("trust = %q, want inferred", stored.Trust)
			}
		})
	}
}

func TestSubmitReflectionSessionWithoutRecord(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	// Act
	result := f.submit(t, "native-without-record", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Assert
	wantStatus(t, result.Items[0], ReflectItemCreated)
	if result.OutcomeStored || result.OutcomeSkipped != ReflectOutcomeSessionNotFound || result.SessionID != "native-without-record" {
		t.Fatalf("result = %+v", result)
	}
	if got := f.get(t, result.Items[0].ID).Session; got != "native-without-record" {
		t.Errorf("session = %q", got)
	}
}

func TestSubmitReflectionLaterOutcomeWins(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.session(t, "n1", reflectClock)
	f.submit(t, "n1")
	// Act
	_, err := f.app.SubmitReflection(context.Background(), ReflectSubmitOptions{
		ReflectionSessionRef: reflectRef(sessionID, "claude"), Outcome: domain.SessionOutcomeFailed, OutcomeNote: "Deploy broke"})
	// Assert
	if err != nil {
		t.Fatal(err)
	}
	session, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil || session.Outcome != "failed" || session.OutcomeNote != "Deploy broke" {
		t.Errorf("session = %+v, %v", session, err)
	}
}

func TestSubmitReflectionContradiction(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	f.session(t, "n2", reflectClock)
	const trigger = "Staging files on Windows after a case-only rename"
	const advice = "Use git add with core.ignorecase false so the new path is recorded"
	first := f.submit(t, "n1", f.item(domain.TakeawayPositive, trigger, advice))
	// Act: the first takeaway is older, so it wins a score tie with the new
	// item of the same submit.
	f.now = f.now.Add(time.Hour)
	const negated = "Do not use git add with core.ignorecase false so the new path is recorded"
	result := f.submit(t, "n2",
		f.item(domain.TakeawayNegative, trigger, advice),  // opposite polarity, same advice: agrees
		f.item(domain.TakeawayPositive, trigger, negated), // same polarity, one side negated
		f.item(domain.TakeawayNegative, trigger, negated)) // opposite polarity, one side negated
	// Assert
	want := []string{"", first.Items[0].ID, first.Items[0].ID}
	for i, item := range result.Items {
		wantStatus(t, item, ReflectItemCreated)
		if item.Contradicts != want[i] {
			t.Errorf("item %d contradicts = %q, want %q", i, item.Contradicts, want[i])
		}
	}
}

func TestSubmitReflectionRedactsSecrets(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.session(t, "n1", reflectClock)
	secret := fake("ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB")
	item := f.item(domain.TakeawayNegative, "Pushing with the token "+secret+" in the remote URL",
		"Read the token "+secret+" from the credential manager instead")
	item.Body = "The token " + secret + " leaked into the log."
	// Act
	result, err := f.app.SubmitReflection(context.Background(), ReflectSubmitOptions{
		ReflectionSessionRef: reflectRef("n1", "claude"), Outcome: domain.SessionOutcomePartial,
		OutcomeNote: "Rotated " + secret, Takeaways: []TakeawaySubmission{item}})
	// Assert
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, result.Items[0], ReflectItemCreated)
	if strings.Contains(result.Items[0].ID, "ghp") || strings.Contains(result.OutcomeNote, secret) {
		t.Errorf("result leaks the secret: %+v", result)
	}
	assertNoSecretInTree(t, f.dataDir, secret)
	session, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil || !strings.Contains(session.OutcomeNote, redactedMarker) {
		t.Errorf("outcome note = %q, %v", session.OutcomeNote, err)
	}
}

func TestSubmitReflectionRefusalMessageIsRedacted(t *testing.T) {
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	secret := fake("ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB")
	item := f.item(domain.TakeawayPolarity(secret), pgTrigger, pgAdvice)
	result := f.submit(t, "n1", item)
	wantRefused(t, result.Items[0], ReflectRefusalCode(domain.TakeawayCodeUnknownPolarity))
	if strings.Contains(result.Items[0].Message, secret) {
		t.Errorf("message echoes the secret: %q", result.Items[0].Message)
	}
}

func assertNoSecretInTree(t *testing.T, root, secret string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(raw), secret) {
			t.Errorf("%s contains the secret", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSubmitReflectionValidatesCall(t *testing.T) {
	f := newReflectFixture(t, nil)
	cases := []ReflectSubmitOptions{
		{ProjectID: "demo", Harness: "claude"},
		{SessionID: "n1", Harness: "claude"},
		{ProjectID: "auto", SessionID: "n1", Harness: "claude"},
		{ProjectID: "demo", SessionID: "n1", Harness: "!!!"},
		{ProjectID: "demo", SessionID: "n1", Harness: "claude", Origin: "robot"},
		{ProjectID: "demo", SessionID: "n1", Harness: "claude", Outcome: "great"},
		{ProjectID: "demo", SessionID: "n1", Harness: "claude", OutcomeNote: "note without outcome"},
		{ProjectID: "demo", SessionID: "n1", Harness: "claude", Outcome: domain.SessionOutcomeSuccess, OutcomeNote: "two\nlines"},
	}
	for _, opts := range cases {
		if _, err := f.app.SubmitReflection(context.Background(), opts); err == nil {
			t.Errorf("SubmitReflection(%+v) succeeded", opts)
		}
	}
}

func TestSubmitReflectionServerModeUnsupported(t *testing.T) {
	app := New(config.Default(), Dependencies{})
	_, err := app.SubmitReflection(context.Background(), ReflectSubmitOptions{SessionID: "n1"})
	if !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("err = %v, want unsupported", err)
	}
}

func TestSubmitReflectionSessionBinding(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	codex := f.sessionOf(t, "codex", "c1", reflectClock.Add(-time.Hour), time.Time{})
	old := f.sessionOf(t, "claude", "old", reflectClock.Add(-72*time.Hour), reflectClock.Add(-48*time.Hour))
	recent := f.sessionOf(t, "claude", "recent", reflectClock.Add(-30*time.Hour), reflectClock.Add(-reflectAgentSessionWindow))
	item := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	cases := []struct {
		name string
		opts ReflectSubmitOptions
		want ReflectRefusalCode
		// noRecord: takeaways are written, the outcome is skipped.
		noRecord bool
	}{
		{name: "another harness's session id", opts: ReflectSubmitOptions{
			ReflectionSessionRef: ReflectionSessionRef{SessionID: codex, Harness: "claude"}},
			want: ReflectCodeSessionMismatch},
		{name: "another harness's own id", opts: ReflectSubmitOptions{
			ReflectionSessionRef: ReflectionSessionRef{SessionID: "c1", Harness: "claude"}}, noRecord: true},
		{name: "agent on an old ended session", opts: ReflectSubmitOptions{SessionID: old}, want: ReflectCodeSessionClosed},
		{name: "agent by harness id on an old ended session", opts: ReflectSubmitOptions{SessionID: "old"},
			want: ReflectCodeSessionClosed},
		{name: "harness id of another machine's session", opts: ReflectSubmitOptions{
			ReflectionSessionRef: ReflectionSessionRef{SessionID: "old", Machine: otherMachineOf}}, noRecord: true},
		{name: "agent within the window", opts: ReflectSubmitOptions{SessionID: recent}},
		{name: "worker on an old ended session", opts: ReflectSubmitOptions{SessionID: old,
			Origin: domain.TakeawayOriginWorker, Model: "local-model"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Takeaways = []TakeawaySubmission{item}
			tc.opts.Outcome = domain.SessionOutcomeSuccess
			// Act
			result, err := f.submitErr(tc.opts)
			// Assert
			if got := reflectCallCode(err); got != tc.want {
				t.Fatalf("code = %q (err %v), want %q", got, err, tc.want)
			}
			if tc.want == "" && (len(result.Items) != 1 || result.Items[0].Status == ReflectItemRefused ||
				result.OutcomeStored == tc.noRecord) {
				t.Fatalf("result = %+v", result)
			}
			if tc.noRecord && result.OutcomeSkipped != ReflectOutcomeSessionNotFound {
				t.Fatalf("outcome skipped = %q, want session_not_found", result.OutcomeSkipped)
			}
		})
	}
	session, err := f.store.GetSession(context.Background(), "demo", codex)
	if err != nil || session.Outcome != "" {
		t.Errorf("mismatched session got an outcome: %+v, %v", session, err)
	}
}

// otherMachineOf is a machine that holds no session record of the fixture.
func otherMachineOf(string) (domain.Machine, error) {
	return domain.Machine{ID: "01jdxk2m3n4p5q6r7s8t9v0w4z", Name: "other-host"}, nil
}

func TestSubmitReflectionCallRefusals(t *testing.T) {
	limit := 2
	off := newReflectFixture(t, func(cfg *config.BrainConfig) { cfg.Reflection.Mode = config.ReflectionModeOff })
	capped := newReflectFixture(t, func(cfg *config.BrainConfig) { cfg.Reflection.MaxPerSession = &limit })
	secret := fake("ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB")
	many := make([]TakeawaySubmission, 4*limit+1)
	for i := range many {
		many[i] = capped.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	}
	cases := []struct {
		name string
		f    *reflectFixture
		opts ReflectSubmitOptions
		want ReflectRefusalCode
	}{
		{name: "reflection off, agent", f: off, opts: ReflectSubmitOptions{SessionID: "n1"}, want: ReflectCodeReflectionOff},
		{name: "reflection off, worker", f: off, opts: ReflectSubmitOptions{SessionID: "n1",
			Origin: domain.TakeawayOriginWorker, Model: "m"}, want: ReflectCodeReflectionOff},
		{name: "too many items", f: capped, opts: ReflectSubmitOptions{SessionID: "n1", Takeaways: many},
			want: ReflectCodeTooManyItems},
		{name: "secret-looking session id", f: capped, opts: ReflectSubmitOptions{SessionID: secret},
			want: ReflectCodeInvalidSession},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.f.submitErr(tc.opts)
			if got := reflectCallCode(err); got != tc.want {
				t.Fatalf("code = %q (err %v), want %q", got, err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error echoes the secret: %v", err)
			}
			if !errors.Is(err, domain.ErrValidation) {
				t.Errorf("err = %v, want a validation error", err)
			}
		})
	}
	if got := len(capped.takeaways(t)); got != 0 {
		t.Errorf("files = %d, want 0", got)
	}
}

func TestSubmitReflectionHumanOriginIsNotQuarantined(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, func(cfg *config.BrainConfig) {
		seen := 2
		cfg.Reflection.AutoAcceptSeen = &seen
		cfg.Security.QuarantineAgent = true
	})
	day1 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f.session(t, "n1", day1)
	f.session(t, "n2", day1.Add(48*time.Hour))
	item := []TakeawaySubmission{f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)}
	first, err := f.submitErr(ReflectSubmitOptions{SessionID: "n1", Origin: domain.TakeawayOriginHuman, Takeaways: item})
	if err != nil {
		t.Fatal(err)
	}
	// Act
	_, err = f.submitErr(ReflectSubmitOptions{SessionID: "n2", Origin: domain.TakeawayOriginHuman, Takeaways: item})
	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if stored := f.get(t, first.Items[0].ID); stored.Status != domain.TakeawayAccepted || stored.Trust != domain.TrustInferred {
		t.Fatalf("stored = %+v, want auto-accepted", stored)
	}
}

func TestSubmitReflectionGlobalAutoAcceptUsesSubmittingProject(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, func(cfg *config.BrainConfig) {
		seen := 2
		cfg.Reflection.AutoAcceptSeen = &seen
	})
	day1 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f.session(t, "n1", day1)
	f.session(t, "n2", day1.Add(48*time.Hour))
	global := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	global.Scope = domain.TakeawayScopeGlobal
	first := f.submit(t, "n1", global)
	// Act
	f.submit(t, "n2", global)
	// Assert
	if stored := f.get(t, first.Items[0].ID); stored.ProjectID != "" || stored.Status != domain.TakeawayAccepted {
		t.Fatalf("stored = %+v, want an accepted global takeaway", stored)
	}
}

func TestSubmitReflectionOneSessionTwoIDForms(t *testing.T) {
	// Arrange: the takeaway is written before the session record exists, so
	// it names the harness id; the record appears later.
	f := newReflectFixture(t, func(cfg *config.BrainConfig) {
		limit := 1
		cfg.Reflection.MaxPerSession = &limit
	})
	first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	sessionID := f.session(t, "n1", reflectClock)
	// Act
	again, err := f.submitErr(ReflectSubmitOptions{SessionID: sessionID, Takeaways: []TakeawaySubmission{
		f.item(domain.TakeawayNegative, pgTrigger, pgAdvice),
		f.item(domain.TakeawayPositive, "Building the Windows launcher binary", "Use the windowsgui linker flag so no console window flashes"),
	}})
	// Assert
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, again.Items[0], ReflectItemReinforced)
	wantRefused(t, again.Items[1], ReflectCodeOverLimit)
	if stored := f.get(t, first.Items[0].ID); stored.Seen != 1 || len(stored.ReinforcedBy) != 0 {
		t.Errorf("stored = %+v, want the same session counted once", stored)
	}
}

func TestSubmitReflectionOutcomeReplayDoesNotWrite(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.session(t, "n1", reflectClock)
	f.submit(t, "n1")
	before, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil {
		t.Fatal(err)
	}
	// Act
	result := f.submit(t, "n1")
	// Assert
	after, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil || !after.UpdatedAt.Equal(before.UpdatedAt) || !result.OutcomeStored {
		t.Errorf("replay: before %v after %v, result %+v, %v", before.UpdatedAt, after.UpdatedAt, result, err)
	}
}

func TestSubmitReflectionRedactsModel(t *testing.T) {
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	secret := fake("ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB")
	result, err := f.submitErr(ReflectSubmitOptions{SessionID: "n1", Model: "model " + secret,
		Takeaways: []TakeawaySubmission{f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)}})
	if err != nil {
		t.Fatal(err)
	}
	if model := f.get(t, result.Items[0].ID).Model; strings.Contains(model, secret) || !strings.Contains(model, redactedMarker) {
		t.Errorf("model = %q", model)
	}
}

func TestSubmitReflectionEvidenceOfAnotherProject(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	ctx := context.Background()
	if err := f.store.PutProject(ctx, domain.Project{ID: "other", Name: "Other",
		Kind: domain.ProjectKindOther, CreatedAt: reflectClock.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	foreign, err := f.app.Attempt(ctx, AttemptInput{ProjectID: "other", Title: "Foreign attempt",
		Hypothesis: "It works elsewhere", Result: "It failed", Reason: "Different setup"})
	if err != nil {
		t.Fatal(err)
	}
	item := f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)
	item.Evidence = []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceAttempt, ID: foreign.Attempt.ID}}
	// Act
	result := f.submit(t, "n1", item)
	// Assert
	wantRefused(t, result.Items[0], ReflectCodeEvidenceNotFound)
}

func TestSubmitReflectionRejectedBeforeCASRetry(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	f.session(t, "n1", reflectClock)
	f.session(t, "n2", reflectClock)
	first := f.submit(t, "n1", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	racing := &racingTakeawayStore{TakeawayStore: f.store, races: 1, race: func(tk *domain.Takeaway) error {
		next, err := domain.ApplyTakeawayTransition(*tk, domain.TakeawayRejected, domain.TakeawayReviewerHuman, f.now)
		*tk = next
		return err
	}}
	f.app.deps.Takeaways = racing
	// Act
	result := f.submit(t, "n2", f.item(domain.TakeawayNegative, pgTrigger, pgAdvice))
	// Assert
	wantRefused(t, result.Items[0], ReflectRefusalCode(domain.TakeawayCodeClosed))
	if stored := f.get(t, first.Items[0].ID); stored.Status != domain.TakeawayRejected || stored.Seen != 1 {
		t.Errorf("stored = %+v", stored)
	}
}

func TestSubmitReflectionContradictionReachesReview(t *testing.T) {
	const trigger = "Staging files on Windows after a case-only rename"
	const advice = "Use git add with core.ignorecase false so the new path is recorded"
	const negated = "Do not use git add with core.ignorecase false so the new path is recorded"
	cases := []struct {
		name   string
		second TakeawaySubmission
		want   int
	}{
		{name: "near match, exactly one side negated",
			second: TakeawaySubmission{Polarity: domain.TakeawayPositive, Trigger: trigger, Recommendation: negated}, want: 1},
		{name: "agreeing positive and negative pair",
			second: TakeawaySubmission{Polarity: domain.TakeawayNegative, Trigger: trigger, Recommendation: advice}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: two live takeaways of project demo, from two sessions.
			f := newReflectFixture(t, nil)
			f.session(t, "n1", reflectClock)
			f.session(t, "n2", reflectClock)
			first := f.submit(t, "n1", f.item(domain.TakeawayPositive, trigger, advice))
			f.now = f.now.Add(time.Hour)
			second := f.item(tc.second.Polarity, tc.second.Trigger, tc.second.Recommendation)
			created := f.submit(t, "n2", second)
			wantStatus(t, created.Items[0], ReflectItemCreated)
			// Act: the entry point of brain review.
			findings, err := f.app.Findings(context.Background(), "demo")
			// Assert
			if err != nil {
				t.Fatalf("Findings: %v", err)
			}
			var got []Finding
			for _, finding := range findings {
				if finding.Kind == FindingTakeawayContradiction {
					got = append(got, finding)
				}
			}
			if len(got) != tc.want {
				t.Fatalf("contradiction findings = %+v, want %d", got, tc.want)
			}
			if tc.want == 0 {
				return
			}
			ids := []string{first.Items[0].ID, created.Items[0].ID}
			if got[0].Evidence != ids[0]+", "+ids[1] {
				t.Errorf("evidence = %q, want the ids %v", got[0].Evidence, ids)
			}
			for _, text := range []string{"Staging files", "core.ignorecase", "new path"} {
				if strings.Contains(got[0].Message, text) || strings.Contains(got[0].Evidence, text) {
					t.Errorf("finding carries takeaway text %q: %+v", text, got[0])
				}
			}
		})
	}
}

// A worker submit on a session whose record already holds an outcome (the
// agent reflected first) is refused as a whole before anything is written.
func TestSubmitReflectionWorkerRefusesASessionWithAnOutcome(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.sessionOf(t, "claude", "n1", reflectClock.Add(-2*time.Hour), reflectClock.Add(-time.Hour))
	if _, err := f.store.MutateSession(context.Background(), "demo", sessionID, time.Time{}, func(s *domain.Session) error {
		s.Outcome, s.OutcomeNote = string(domain.SessionOutcomeSuccess), "The agent reflected"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Act
	result, err := f.submitErr(ReflectSubmitOptions{ReflectionSessionRef: ReflectionSessionRef{SessionID: sessionID},
		Origin: domain.TakeawayOriginWorker, Model: "local-model", Outcome: domain.SessionOutcomeFailed,
		Takeaways: []TakeawaySubmission{f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)}})
	// Assert
	if got := reflectCallCode(err); got != ReflectCodeAlreadyReflected || len(result.Items) != 0 {
		t.Fatalf("code = %q (err %v), result %+v", got, err, result)
	}
	if list := f.takeaways(t); len(list) != 0 {
		t.Errorf("takeaways written: %d", len(list))
	}
	session, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil || session.Outcome != "success" || session.OutcomeNote != "The agent reflected" {
		t.Errorf("session = %+v, %v", session, err)
	}
}

// The agent path keeps its rule: a later agent outcome replaces an earlier one.
func TestSubmitReflectionAgentStillReplacesAnOutcome(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.session(t, "n1", reflectClock)
	f.submit(t, "n1")
	// Act
	result, err := f.submitErr(ReflectSubmitOptions{ReflectionSessionRef: ReflectionSessionRef{SessionID: sessionID},
		Outcome: domain.SessionOutcomePartial, Takeaways: []TakeawaySubmission{f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)}})
	// Assert
	if err != nil || !result.OutcomeStored || len(result.Items) != 1 || result.Items[0].Status == ReflectItemRefused {
		t.Fatalf("result = %+v, %v", result, err)
	}
	session, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil || session.Outcome != "partial" {
		t.Errorf("session = %+v, %v", session, err)
	}
}

// outcomeRaceSessions stores an outcome on the record just before the
// submit's outcome mutation, as the agent path would in a race.
type outcomeRaceSessions struct {
	ports.SessionStore
}

func (s outcomeRaceSessions) MutateSession(ctx context.Context, projectID, id string, expected time.Time,
	mutate func(*domain.Session) error) (domain.Session, error) {
	if _, err := s.SessionStore.MutateSession(ctx, projectID, id, time.Time{}, func(session *domain.Session) error {
		session.Outcome, session.OutcomeNote = string(domain.SessionOutcomeSuccess), "The agent won the race"
		return nil
	}); err != nil {
		return domain.Session{}, err
	}
	return s.SessionStore.MutateSession(ctx, projectID, id, expected, mutate)
}

// The outcome mutation of a worker submit never overwrites an outcome stored
// meanwhile; the takeaways already written stay and the result says why.
func TestSubmitReflectionWorkerNeverOverwritesAnOutcome(t *testing.T) {
	// Arrange
	f := newReflectFixture(t, nil)
	sessionID := f.sessionOf(t, "claude", "n1", reflectClock.Add(-2*time.Hour), reflectClock.Add(-time.Hour))
	f.app = New(f.app.cfg, Dependencies{Store: f.store, Sessions: outcomeRaceSessions{f.store}, Takeaways: f.store,
		Now: func() time.Time { return f.now }})
	// Act
	result, err := f.submitErr(ReflectSubmitOptions{ReflectionSessionRef: ReflectionSessionRef{SessionID: sessionID},
		Origin: domain.TakeawayOriginWorker, Model: "local-model", Outcome: domain.SessionOutcomeFailed,
		Takeaways: []TakeawaySubmission{f.item(domain.TakeawayNegative, pgTrigger, pgAdvice)}})
	// Assert
	if err != nil || result.OutcomeStored || result.OutcomeSkipped != ReflectOutcomeHasOutcome || len(result.Items) != 1 {
		t.Fatalf("result = %+v, %v", result, err)
	}
	session, err := f.store.GetSession(context.Background(), "demo", sessionID)
	if err != nil || session.Outcome != "success" || session.OutcomeNote != "The agent won the race" {
		t.Errorf("session = %+v, %v", session, err)
	}
}
