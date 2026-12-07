package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

const (
	reflectTakeawayID = "tk-2026-12-06-run-tests-serially-01jdxk2m3n4p5q6r7s8t9v0w1x"
	reflectGlobalID   = "tk-2026-12-06-global-lesson-01jdxk2m3n4p5q6r7s8t9v0w2y"
	reflectNativeID   = "native-session-1"
)

// reflectFake is a Backend plus ReflectBackend that records every call and
// answers with the configured results.
type reflectFake struct {
	fakeBackend
	prepares  []app.ReflectionSessionRef
	submits   []app.ReflectSubmitOptions
	feedbacks []app.TakeawayFeedbackOptions
	lists     []app.TakeawayListOptions
	submit    app.ReflectSubmitResult
	takeaways []domain.Takeaway
	err       error
}

func (f *reflectFake) PrepareReflection(_ context.Context, ref app.ReflectionSessionRef) (app.ReflectionPack, error) {
	f.prepares = append(f.prepares, ref)
	if f.err != nil {
		return app.ReflectionPack{}, f.err
	}
	return app.ReflectionPack{
		SessionFound: true,
		Session:      &app.ReflectionSessionSummary{ID: "ses-2026-12-06-claude-0011", Harness: "claude"},
		Records:      []app.ReflectionRecord{{Kind: "attempt", ID: "attempt-1", Title: "parallel postgres", Match: "session"}},
		RecordsTotal: 1, FailedCalls: []app.ReflectionFailedCall{}, Commits: []app.ReflectionCommit{},
		DecisionLines: []string{}, Rubric: app.ReflectionRubric, RubricVersion: app.ReflectionRubricVersion,
		Schema: json.RawMessage(app.TakeawayDraftSchema), Limits: app.ReflectionLimits{MaxPerSession: 5},
	}, nil
}

func (f *reflectFake) SubmitReflection(_ context.Context, opts app.ReflectSubmitOptions) (app.ReflectSubmitResult, error) {
	f.submits = append(f.submits, opts)
	return f.submit, f.err
}

func (f *reflectFake) TakeawayFeedback(_ context.Context, opts app.TakeawayFeedbackOptions) (app.TakeawayFeedbackResult, error) {
	f.feedbacks = append(f.feedbacks, opts)
	if f.err != nil {
		return app.TakeawayFeedbackResult{}, f.err
	}
	return app.TakeawayFeedbackResult{ID: opts.ID, ProjectID: "alpha", Helpful: domain.TakeawayHelpful{Up: 1}}, nil
}

func (f *reflectFake) ListTakeaways(_ context.Context, opts app.TakeawayListOptions) (TakeawayList, error) {
	f.lists = append(f.lists, opts)
	return TakeawayList{Takeaways: f.takeaways, Problems: []ideasview.Problem{}}, f.err
}

func reflectTakeaway(id, project string, polarity domain.TakeawayPolarity) domain.Takeaway {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	return domain.Takeaway{
		ID: id, ProjectID: project, Polarity: polarity, Category: domain.TakeawayTooling,
		Scope: domain.TakeawayScopeProject, Status: domain.TakeawayProposed, Seen: 2,
		Trigger: "Running the Postgres packages in parallel", Recommendation: "Run them with -p 1",
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "abcdef1"}},
		Origin:   domain.TakeawayOriginAgent, CreatedAt: at, UpdatedAt: at, Body: "planted body text",
	}
}

const reflectDraft = `{"polarity":"negative","category":"tooling","trigger":"Running the Postgres packages in parallel",` +
	`"recommendation":"Run them with -p 1","evidence":[{"kind":"commit","id":"abcdef1"}]}`

func refusalOf(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	if result["isError"] != true {
		t.Fatalf("isError = %v, want true: %v", result["isError"], result)
	}
	return structured(t, result)
}

func TestReflectPrepareResolvesTheProjectAndRendersThePack(t *testing.T) {
	// Arrange
	backend := &reflectFake{}

	// Act
	result := toolCall(t, backend, "brain_reflect",
		`{"action":"prepare","session_id":"`+reflectNativeID+`","harness":"claude"}`)

	// Assert
	if len(backend.prepares) != 1 {
		t.Fatalf("prepares = %d", len(backend.prepares))
	}
	ref := backend.prepares[0]
	if ref.ProjectID != "alpha" || ref.SessionID != reflectNativeID || ref.Harness != "claude" {
		t.Fatalf("ref = %+v", ref)
	}
	text := resultText(t, result)
	for _, want := range []string{"attempt attempt-1", "rubric 1", "takeaway schema", "brain_reflect(action=submit)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text misses %q:\n%s", want, text)
		}
	}
	pack := structured(t, result)["pack"].(map[string]any)
	if pack["session_found"] != true || pack["rubric_version"] != float64(1) {
		t.Fatalf("pack = %v", pack)
	}
}

func TestReflectPrepareAndSubmitNeedTheSessionPair(t *testing.T) {
	for _, args := range []string{
		`{"action":"prepare","harness":"claude"}`,
		`{"action":"prepare","session_id":"s"}`,
		`{"action":"submit","harness":"claude","takeaways":[]}`,
	} {
		backend := &reflectFake{}
		refusal := refusalOf(t, toolCall(t, backend, "brain_reflect", args))
		if refusal["code"] != RefusalInvalidArguments || len(backend.prepares)+len(backend.submits) != 0 {
			t.Fatalf("%s: refusal = %v", args, refusal)
		}
	}
}

func TestReflectSubmitPassesAgentOriginAndRendersEveryItem(t *testing.T) {
	// Arrange
	backend := &reflectFake{submit: app.ReflectSubmitResult{
		ProjectID: "alpha", SessionID: "ses-2026-12-06-claude-0011", OutcomeStored: true, Outcome: domain.SessionOutcomeSuccess,
		Items: []app.ReflectItemResult{
			{Status: app.ReflectItemCreated, ID: reflectTakeawayID, Contradicts: reflectGlobalID},
			{Status: app.ReflectItemReinforced, ID: reflectGlobalID},
			{Status: app.ReflectItemRefused, Code: "unknown_polarity", Message: "must be positive or negative"},
		},
	}}
	unknown := strings.Replace(reflectDraft, `"negative"`, `"sideways"`, 1)

	// Act
	result := toolCall(t, backend, "brain_reflect", `{"action":"submit","session_id":"`+reflectNativeID+
		`","harness":"claude","outcome":"success","outcome_note":"done","model":"m-1","takeaways":[`+
		reflectDraft+`,`+reflectDraft+`,`+unknown+`]}`)

	// Assert
	if result["isError"] == true {
		t.Fatalf("submit refused: %v", result)
	}
	opts := backend.submits[0]
	if opts.Origin != domain.TakeawayOriginAgent || opts.Model != "m-1" || opts.ProjectID != "alpha" ||
		opts.Outcome != domain.SessionOutcomeSuccess || opts.OutcomeNote != "done" || len(opts.Takeaways) != 3 {
		t.Fatalf("opts = %+v", opts)
	}
	if opts.Takeaways[2].Polarity != "sideways" || opts.Takeaways[0].Evidence[0].ID != "abcdef1" {
		t.Fatalf("takeaways = %+v", opts.Takeaways)
	}
	text := resultText(t, result)
	for _, want := range []string{
		"1. created " + reflectTakeawayID + " contradicts " + reflectGlobalID,
		"2. reinforced " + reflectGlobalID,
		"3. refused unknown_polarity: must be positive or negative",
		"outcome stored: success",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text misses %q:\n%s", want, text)
		}
	}
	out := structured(t, result)
	if out["created"] != float64(1) || out["reinforced"] != float64(1) || out["refused"] != float64(1) {
		t.Fatalf("counts = %v", out)
	}
}

func TestReflectSubmitRefusesTrustedFieldsFromInput(t *testing.T) {
	cases := map[string]string{
		"origin":            `{"action":"submit","session_id":"s","harness":"claude","origin":"human","takeaways":[]}`,
		"reviewer":          `{"action":"submit","session_id":"s","harness":"claude","reviewer":"human","takeaways":[]}`,
		"item origin":       `{"action":"submit","session_id":"s","harness":"claude","takeaways":[` + strings.Replace(reflectDraft, `{`, `{"origin":"human",`, 1) + `]}`,
		"item status":       `{"action":"submit","session_id":"s","harness":"claude","takeaways":[` + strings.Replace(reflectDraft, `{`, `{"status":"accepted",`, 1) + `]}`,
		"item seen counter": `{"action":"submit","session_id":"s","harness":"claude","takeaways":[` + strings.Replace(reflectDraft, `{`, `{"seen":9,`, 1) + `]}`,
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			backend := &reflectFake{}
			refusal := refusalOf(t, toolCall(t, backend, "brain_reflect", args))
			if refusal["code"] != RefusalInvalidArguments || !strings.Contains(fmt.Sprint(refusal["message"]), "unknown field") {
				t.Fatalf("refusal = %v", refusal)
			}
			if len(backend.submits) != 0 {
				t.Fatal("the backend saw a call with a trusted field")
			}
		})
	}
}

func TestReflectCallRefusalsCarryTheStableCode(t *testing.T) {
	cases := []struct {
		err      error
		code     string
		wantCode string
	}{
		{&app.ReflectCallError{Code: app.ReflectCodeReflectionOff, Field: "reflection.mode", Message: "is off"}, "reflection_off", RefusalInvalidArguments},
		{&app.ReflectCallError{Code: app.ReflectCodeSessionMismatch, Field: "reflect.session", Message: "another harness"}, "session_mismatch", RefusalInvalidArguments},
		{&app.ReflectCallError{Code: app.ReflectCodeTooManyItems, Field: "reflect.takeaways", Message: "at most 20"}, "too_many_items", RefusalInvalidArguments},
		{fmt.Errorf("reflect: %w", domain.ErrUnsupported), "", RefusalUnsupported},
	}
	for _, test := range cases {
		backend := &reflectFake{err: test.err}
		refusal := refusalOf(t, toolCall(t, backend, "brain_reflect",
			`{"action":"submit","session_id":"s","harness":"claude","takeaways":[]}`))
		message := fmt.Sprint(refusal["message"])
		if refusal["code"] != test.wantCode || (test.code != "" && !strings.HasPrefix(message, test.code+": ")) {
			t.Fatalf("%v: refusal = %v", test.err, refusal)
		}
		if strings.Count(message, test.code) > 1 && test.code != "" {
			t.Fatalf("code repeated: %q", message)
		}
	}
}

func TestReflectSubmitWithCompleteResultsAndAnErrorIsAWarning(t *testing.T) {
	// Arrange
	backend := &reflectFake{
		submit: app.ReflectSubmitResult{ProjectID: "alpha", SessionID: "s",
			Items: []app.ReflectItemResult{{Status: app.ReflectItemCreated, ID: reflectTakeawayID}}},
		err: errors.New("index update failed"),
	}

	// Act
	result := toolCall(t, backend, "brain_reflect",
		`{"action":"submit","session_id":"s","harness":"claude","takeaways":[`+reflectDraft+`]}`)

	// Assert
	if result["isError"] == true {
		t.Fatalf("complete submit reported as failure: %v", result)
	}
	if warning := fmt.Sprint(structured(t, result)["warning"]); !strings.Contains(warning, "index update failed") {
		t.Fatalf("warning = %q", warning)
	}
	if !strings.Contains(resultText(t, result), "1. created "+reflectTakeawayID) {
		t.Fatalf("text = %s", resultText(t, result))
	}
}

func TestReflectSubmitWithPartialResultsIsAFailure(t *testing.T) {
	backend := &reflectFake{
		submit: app.ReflectSubmitResult{ProjectID: "alpha", SessionID: "s",
			Items: []app.ReflectItemResult{{Status: app.ReflectItemCreated, ID: reflectTakeawayID}}},
		err: errors.New("disk full"),
	}
	refusal := refusalOf(t, toolCall(t, backend, "brain_reflect",
		`{"action":"submit","session_id":"s","harness":"claude","takeaways":[`+reflectDraft+`,`+reflectDraft+`]}`))
	if refusal["code"] != RefusalFailed {
		t.Fatalf("refusal = %v", refusal)
	}
}

func TestReflectFeedbackBindsTheVotingSession(t *testing.T) {
	// Arrange
	backend := &reflectFake{}

	// Act
	result := toolCall(t, backend, "brain_reflect", `{"action":"feedback","id":"`+reflectTakeawayID+
		`","helpful":false,"session_id":"`+reflectNativeID+`","harness":"codex"}`)

	// Assert
	opts := backend.feedbacks[0]
	if opts.ID != reflectTakeawayID || opts.Helpful || opts.SessionID != reflectNativeID ||
		opts.Harness != "codex" || opts.ProjectID != "alpha" {
		t.Fatalf("opts = %+v", opts)
	}
	if !strings.Contains(resultText(t, result), "helpful up 1, down 0") {
		t.Fatalf("text = %s", resultText(t, result))
	}
	for _, args := range []string{
		`{"action":"feedback","id":"` + reflectTakeawayID + `","session_id":"s","harness":"codex"}`,
		`{"action":"feedback","id":"` + reflectTakeawayID + `","helpful":true}`,
		`{"action":"feedback","helpful":true,"session_id":"s","harness":"codex"}`,
	} {
		if refusal := refusalOf(t, toolCall(t, backend, "brain_reflect", args)); refusal["code"] != RefusalInvalidArguments {
			t.Fatalf("%s: refusal = %v", args, refusal)
		}
	}
	if len(backend.feedbacks) != 1 {
		t.Fatalf("feedbacks = %d", len(backend.feedbacks))
	}
}

func TestReflectListPassesFiltersAndMarksTextAsData(t *testing.T) {
	// Arrange
	backend := &reflectFake{takeaways: []domain.Takeaway{
		reflectTakeaway(reflectTakeawayID, "alpha", domain.TakeawayNegative),
		reflectTakeaway(reflectGlobalID, "", domain.TakeawayPositive),
	}}

	// Act
	result := toolCall(t, backend, "brain_reflect",
		`{"action":"list","project":"alpha","include_global":true,"polarity":" Negative ","status":"PROPOSED","scope":"Project","limit":5}`)

	// Assert
	opts := backend.lists[0]
	if opts.ProjectID != "alpha" || !opts.IncludeGlobal || opts.Polarity != domain.TakeawayNegative ||
		opts.Status != domain.TakeawayProposed || opts.Scope != domain.TakeawayScopeProject || opts.Limit != 5 {
		t.Fatalf("opts = %+v", opts)
	}
	text := resultText(t, result)
	if !strings.Contains(text, app.LessonsDataLine) || !strings.Contains(text, "avoid: Running the Postgres") {
		t.Fatalf("text = %s", text)
	}
	if strings.Contains(text, "planted body text") {
		t.Fatal("list text carries the body")
	}
	rows := structured(t, result)["takeaways"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["path"] != "projects/alpha/takeaways/"+reflectTakeawayID+".md" {
		t.Fatalf("rows = %v", rows)
	}
	if _, ok := rows[0].(map[string]any)["body"]; ok {
		t.Fatal("list row carries the body")
	}
}

func TestReflectListHonoursTheProjectAllowlist(t *testing.T) {
	backend := &reflectFake{takeaways: []domain.Takeaway{
		reflectTakeaway(reflectTakeawayID, "beta", domain.TakeawayNegative),
		reflectTakeaway(reflectGlobalID, "", domain.TakeawayPositive),
	}}
	result := policyCall(t, backend, Policy{Projects: []string{"alpha"}}, "brain_reflect", `{"action":"list"}`)
	rows := structured(t, result)["takeaways"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != reflectGlobalID || backend.lists[0].ProjectID != "alpha" {
		t.Fatalf("rows = %v, opts = %+v", rows, backend.lists[0])
	}
}

func TestReflectReadOnlyServerServesPrepareAndRefusesSubmit(t *testing.T) {
	backend := &reflectFake{}
	policy := Policy{ReadOnly: true}
	if !policyTools(t, backend, policy)["brain_reflect"] {
		t.Fatal("read-only server dropped brain_reflect")
	}
	prepare := policyCall(t, backend, policy, "brain_reflect", `{"action":"prepare","session_id":"s","harness":"claude"}`)
	if prepare["isError"] == true {
		t.Fatalf("prepare refused: %v", prepare)
	}
	submit := policyCall(t, backend, policy, "brain_reflect", `{"action":"submit","session_id":"s","harness":"claude"}`)
	if refusal := refusalOf(t, submit); refusal["code"] != RefusalUnsupported || len(backend.submits) != 0 {
		t.Fatalf("refusal = %v", refusal)
	}
}

func TestJudgeRefusesTakeawaysForBothActionsBeforeTheBackend(t *testing.T) {
	for _, action := range []string{"accept", "reject"} {
		t.Run(action, func(t *testing.T) {
			// Arrange
			backend := &reflectFake{}

			// Act: other judge arguments are irrelevant; the refusal comes first.
			refusal := refusalOf(t, toolCall(t, backend, "brain_judge",
				`{"action":"`+action+`","id":"`+reflectTakeawayID+`","reason":"seen twice","trust":"verified"}`))

			// Assert
			if refusal["code"] != RefusalInvalidArguments ||
				!strings.HasPrefix(fmt.Sprint(refusal["message"]), "invalid_reviewer: an agent cannot "+action+" a takeaway") ||
				refusal["try_instead"] != "a person reviews takeaways: ask the user to run brain takeaway accept|reject "+reflectTakeawayID {
				t.Fatalf("refusal = %v", refusal)
			}
			if len(backend.prepares)+len(backend.submits)+len(backend.feedbacks)+len(backend.lists) != 0 {
				t.Fatal("the refusal reached the backend")
			}
		})
	}
}

func TestJudgeAcceptOnADecisionIsNotRefusedAsATakeaway(t *testing.T) {
	result := toolCall(t, &reflectFake{}, "brain_judge", `{"action":"accept","id":"decision-alpha-1"}`)
	if strings.HasPrefix(resultText(t, result), "invalid_reviewer") {
		t.Fatalf("a decision id was refused as a takeaway: %v", result)
	}
}

// Every takeaway hint tells the agent to ask the user; none has the agent
// run brain takeaway itself.
func TestTakeawayHintsAskTheUser(t *testing.T) {
	judge := refusalOf(t, toolCall(t, &reflectFake{}, "brain_judge", `{"action":"reject","id":"`+reflectTakeawayID+`"}`))
	reviewer := refusalFrom(reflectError(&domain.TakeawayError{Code: domain.TakeawayCodeInvalidReviewer,
		Field: "takeaway.reviewer", Message: "auto may only accept"}))
	unsupported := refusalFrom(reflectError(fmt.Errorf("takeaways: %w", domain.ErrUnsupported)))
	for name, hint := range map[string]string{
		"judge":       fmt.Sprint(judge["try_instead"]),
		"reviewer":    reviewer.TryInstead,
		"unsupported": unsupported.TryInstead,
	} {
		if !strings.Contains(hint, "ask the user") {
			t.Fatalf("%s hint does not ask the user: %q", name, hint)
		}
		if i := strings.Index(hint, "brain takeaway"); i >= 0 && !strings.Contains(hint[:i], "ask the user to run") {
			t.Fatalf("%s hint has the agent run brain takeaway: %q", name, hint)
		}
	}
}

func TestReflectRefusesArgumentsOfAnotherAction(t *testing.T) {
	cases := map[string]string{
		"submit status":    `{"action":"submit","session_id":"s","harness":"claude","status":"accepted","takeaways":[]}`,
		"submit scope":     `{"action":"submit","session_id":"s","harness":"claude","scope":"global","takeaways":[]}`,
		"submit id":        `{"action":"submit","session_id":"s","harness":"claude","id":"` + reflectTakeawayID + `"}`,
		"prepare limit":    `{"action":"prepare","session_id":"s","harness":"claude","limit":5}`,
		"feedback global":  `{"action":"feedback","id":"` + reflectTakeawayID + `","helpful":true,"session_id":"s","harness":"claude","include_global":true}`,
		"list session":     `{"action":"list","session_id":"s"}`,
		"prepare polarity": `{"action":"prepare","session_id":"s","harness":"claude","polarity":"negative"}`,
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			backend := &reflectFake{}
			refusal := refusalOf(t, toolCall(t, backend, "brain_reflect", args))
			if refusal["code"] != RefusalInvalidArguments || !strings.Contains(fmt.Sprint(refusal["message"]), "does not take") {
				t.Fatalf("refusal = %v", refusal)
			}
			if len(backend.prepares)+len(backend.submits)+len(backend.feedbacks)+len(backend.lists) != 0 {
				t.Fatal("the backend saw the call")
			}
		})
	}
}
