package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	fakeTakeawayID       = "tk-2026-12-06-run-tests-serially-01jdxk2m3n4p5q6r7s8t9v0w1x"
	fakeGlobalTakeawayID = "tk-2026-12-06-global-lesson-01jdxk2m3n4p5q6r7s8t9v0w2y"
	fakeOtherTakeawayID  = "tk-2026-12-06-other-lesson-01jdxk2m3n4p5q6r7s8t9v0w3z"
)

// fakeTakeaways is the takeaway use-case double; it records the app requests.
type fakeTakeaways struct {
	takeaways []domain.Takeaway
	err       error
	// stepErr is returned next to a stored status change (a failed journal
	// line).
	stepErr error

	lastList     app.TakeawayListOptions
	lastStatus   app.TakeawayStatusOptions
	lastFeedback app.TakeawayFeedbackOptions
	calls        int
}

func newFakeTakeaways() *fakeTakeaways {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	row := func(id, project string, scope domain.TakeawayScope) domain.Takeaway {
		return domain.Takeaway{ID: id, ProjectID: project, Polarity: domain.TakeawayNegative,
			Category: domain.TakeawayTooling, Scope: scope, Status: domain.TakeawayProposed, Seen: 1,
			Trigger: "Running the store packages in parallel", Recommendation: "Run them with -p 1",
			Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "abcdef1"}},
			Origin:   domain.TakeawayOriginAgent, Trust: domain.TrustInferred, CreatedAt: at, UpdatedAt: at,
			Body: "planted body text"}
	}
	return &fakeTakeaways{takeaways: []domain.Takeaway{
		row(fakeTakeawayID, "brain", domain.TakeawayScopeProject),
		row(fakeGlobalTakeawayID, "", domain.TakeawayScopeGlobal),
		row(fakeOtherTakeawayID, "other", domain.TakeawayScopeProject),
	}}
}

func (f *fakeTakeaways) ListTakeaways(_ context.Context, opts app.TakeawayListOptions) (app.TakeawayListResult, error) {
	f.calls++
	f.lastList = opts
	return app.TakeawayListResult{Takeaways: f.takeaways}, f.err
}

func (f *fakeTakeaways) SetTakeawayStatus(_ context.Context, opts app.TakeawayStatusOptions) (app.TakeawayStatusResult, error) {
	f.calls++
	f.lastStatus = opts
	if f.err != nil {
		return app.TakeawayStatusResult{}, f.err
	}
	takeaway := f.takeaways[0]
	takeaway.Status, takeaway.Reviewed, takeaway.Trust = opts.Status, true, domain.TrustVerified
	return app.TakeawayStatusResult{Takeaway: takeaway, Previous: domain.TakeawayProposed, Reason: opts.Reason}, f.stepErr
}

func (f *fakeTakeaways) TakeawayFeedback(_ context.Context, opts app.TakeawayFeedbackOptions) (app.TakeawayFeedbackResult, error) {
	f.calls++
	f.lastFeedback = opts
	if f.err != nil {
		return app.TakeawayFeedbackResult{}, f.err
	}
	return app.TakeawayFeedbackResult{ID: opts.ID, ProjectID: "brain", Helpful: domain.TakeawayHelpful{Up: 1}}, nil
}

func takeawayFixture(t *testing.T) (*testFixture, *fakeTakeaways) {
	t.Helper()
	fixture := newFixture(t)
	fake := newFakeTakeaways()
	fixture.handler.opts.Takeaways = fake
	return fixture, fake
}

func decodeBody(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, body)
	}
	return out
}

func errorReason(t *testing.T, body string) (string, string, string) {
	t.Helper()
	envelope := decodeBody(t, body)["error"].(map[string]any)
	reason, _ := envelope["reason"].(string)
	return envelope["code"].(string), reason, envelope["message"].(string)
}

func TestTakeawayListPassesFiltersAndOmitsBodies(t *testing.T) {
	// Arrange
	fixture, fake := takeawayFixture(t)

	// Act
	got := request(fixture, http.MethodGet,
		"/v1/takeaways?project=brain&include_global=true&polarity=%20Negative%20&status=PROPOSED&scope=Project&limit=7", "", nil)

	// Assert
	if got.Code != http.StatusOK {
		t.Fatalf("list = %d %s", got.Code, got.Body.String())
	}
	opts := fake.lastList
	if opts.ProjectID != "brain" || !opts.IncludeGlobal || opts.Polarity != domain.TakeawayNegative ||
		opts.Status != domain.TakeawayProposed || opts.Scope != domain.TakeawayScopeProject || opts.Limit != 7 {
		t.Fatalf("options = %+v", opts)
	}
	if strings.Contains(got.Body.String(), "planted body text") {
		t.Fatalf("list leaks the body: %s", got.Body.String())
	}
	body := decodeBody(t, got.Body.String())
	rows := body["takeaways"].([]any)
	first := rows[0].(map[string]any)
	if len(rows) != 3 || first["path"] != "projects/brain/takeaways/"+fakeTakeawayID+".md" || body["problems"] == nil {
		t.Fatalf("body = %v", body)
	}
}

func TestTakeawayListValidatesTheQuery(t *testing.T) {
	fixture, fake := takeawayFixture(t)
	for _, query := range []string{"limit=0", "limit=501", "include_global=maybe"} {
		if got := request(fixture, http.MethodGet, "/v1/takeaways?"+query, "", nil); got.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", query, got.Code)
		}
	}
	if got := request(fixture, http.MethodPost, "/v1/takeaways", "{}", nil); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST list = %d", got.Code)
	}
	if fake.calls != 0 {
		t.Fatalf("calls = %d", fake.calls)
	}
}

func TestTakeawayStatusIsAPersonsReview(t *testing.T) {
	// Arrange
	fixture, fake := takeawayFixture(t)

	// Act
	got := request(fixture, http.MethodPost, "/v1/takeaways/"+fakeTakeawayID+"/status",
		`{"status":"Accepted","reason":"confirmed","project":"brain"}`, nil)

	// Assert
	if got.Code != http.StatusOK {
		t.Fatalf("status = %d %s", got.Code, got.Body.String())
	}
	opts := fake.lastStatus
	if opts.Reviewer != domain.TakeawayReviewerHuman || opts.Status != domain.TakeawayAccepted ||
		opts.ID != fakeTakeawayID || opts.ProjectID != "brain" || opts.Reason != "confirmed" {
		t.Fatalf("options = %+v", opts)
	}
	body := decodeBody(t, got.Body.String())
	if body["previous"] != "proposed" || body["takeaway"].(map[string]any)["reviewed"] != true {
		t.Fatalf("body = %v", body)
	}
}

func TestTakeawayStatusStoredWithAFailedJournalLineIsAWarning(t *testing.T) {
	// Arrange
	fixture, fake := takeawayFixture(t)
	fake.stepErr = fmt.Errorf("journal append: %w", errors.New("disk full"))

	// Act
	got := request(fixture, http.MethodPost, "/v1/takeaways/"+fakeTakeawayID+"/status", `{"status":"accepted"}`, nil)

	// Assert
	if got.Code != http.StatusOK {
		t.Fatalf("status = %d %s", got.Code, got.Body.String())
	}
	body := decodeBody(t, got.Body.String())
	if warning, _ := body["warning"].(string); !strings.Contains(warning, "disk full") || body["takeaway"].(map[string]any)["status"] != "accepted" {
		t.Fatalf("body = %v", body)
	}
	fake.stepErr = nil
	if clean := request(fixture, http.MethodPost, "/v1/takeaways/"+fakeTakeawayID+"/status", `{"status":"accepted"}`, nil); strings.Contains(clean.Body.String(), "warning") {
		t.Fatalf("clean change carries a warning: %s", clean.Body.String())
	}
}

func TestTakeawayFeedbackWithoutASessionIsAPersonsVote(t *testing.T) {
	fixture, fake := takeawayFixture(t)
	got := request(fixture, http.MethodPost, "/v1/takeaways/"+fakeTakeawayID+"/feedback", `{"helpful":true,"project":"brain"}`, nil)
	if got.Code != http.StatusOK || fake.lastFeedback.SessionID != "" || fake.lastFeedback.Harness != "" {
		t.Fatalf("feedback = %d %+v", got.Code, fake.lastFeedback)
	}
}

func TestTakeawayStatusRefusesTrustedFieldsAndBadInput(t *testing.T) {
	fixture, fake := takeawayFixture(t)
	path := "/v1/takeaways/" + fakeTakeawayID + "/status"
	cases := []struct {
		body string
		code int
		want string
	}{
		{`{"status":"accepted","reviewer":"auto"}`, http.StatusBadRequest, "invalid_json"},
		{`{"status":"accepted","origin":"human"}`, http.StatusBadRequest, "invalid_json"},
		{`{"reason":"no status"}`, http.StatusBadRequest, "validation"},
		{`not json`, http.StatusBadRequest, "invalid_json"},
	}
	for _, test := range cases {
		got := request(fixture, http.MethodPost, path, test.body, nil)
		if got.Code != test.code {
			t.Fatalf("%s = %d %s", test.body, got.Code, got.Body.String())
		}
		if code, _, _ := errorReason(t, got.Body.String()); code != test.want {
			t.Fatalf("%s code = %s", test.body, code)
		}
	}
	if got := request(fixture, http.MethodPost, "/v1/takeaways/note-1/status", `{"status":"accepted"}`, nil); got.Code != http.StatusBadRequest {
		t.Fatalf("non-takeaway id = %d", got.Code)
	}
	for _, path := range []string{"/v1/takeaways/" + fakeTakeawayID, "/v1/takeaways/" + fakeTakeawayID + "/promote"} {
		if got := request(fixture, http.MethodPost, path, `{}`, nil); got.Code != http.StatusNotFound {
			t.Fatalf("%s = %d", path, got.Code)
		}
	}
	if got := request(fixture, http.MethodGet, path, "", nil); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d", got.Code)
	}
	if fake.calls != 0 {
		t.Fatalf("calls = %d", fake.calls)
	}
}

func TestTakeawayRefusalsCarryTheStableReason(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
		reason string
	}{
		{&domain.TakeawayError{Code: domain.TakeawayCodeInvalidTransition, Field: "takeaway.status", Message: "retired is final"},
			http.StatusBadRequest, "validation", "invalid_transition"},
		{&app.ReflectCallError{Code: app.ReflectCodeSessionMismatch, Field: "reflect.session", Message: "another harness"},
			http.StatusBadRequest, "validation", "session_mismatch"},
		{domain.ErrNotFound, http.StatusNotFound, "not_found", ""},
		{domain.ErrUnsupported, http.StatusBadRequest, "unsupported", ""},
	}
	for _, test := range cases {
		fixture, fake := takeawayFixture(t)
		fake.err = test.err
		got := request(fixture, http.MethodPost, "/v1/takeaways/"+fakeTakeawayID+"/feedback",
			`{"helpful":false,"project":"brain"}`, nil)
		code, reason, message := errorReason(t, got.Body.String())
		if got.Code != test.status || code != test.code || reason != test.reason {
			t.Fatalf("%v = %d %s", test.err, got.Code, got.Body.String())
		}
		if test.reason != "" && (!strings.HasPrefix(message, test.reason+": ") || strings.Count(message, test.reason) != 1) {
			t.Fatalf("message = %q", message)
		}
	}
}

func TestTakeawayFeedbackBindsTheSession(t *testing.T) {
	// Arrange
	fixture, fake := takeawayFixture(t)
	path := "/v1/takeaways/" + fakeTakeawayID + "/feedback"

	// Act
	got := request(fixture, http.MethodPost, path,
		`{"helpful":false,"session_id":"native-1","harness":"codex","project":"brain"}`, nil)

	// Assert
	if got.Code != http.StatusOK {
		t.Fatalf("feedback = %d %s", got.Code, got.Body.String())
	}
	opts := fake.lastFeedback
	if opts.Helpful || opts.ID != fakeTakeawayID || opts.ProjectID != "brain" || opts.SessionID != "native-1" || opts.Harness != "codex" {
		t.Fatalf("options = %+v", opts)
	}
	if body := decodeBody(t, got.Body.String()); body["helpful"].(map[string]any)["up"] != float64(1) {
		t.Fatalf("body = %v", body)
	}
	for _, body := range []string{
		`{"project":"brain"}`,
		`{"helpful":true}`,
		`{"helpful":true,"project":"brain","session_id":"native-1"}`,
	} {
		if got := request(fixture, http.MethodPost, path, body, nil); got.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", body, got.Code)
		}
	}
	if fake.calls != 1 {
		t.Fatalf("calls = %d", fake.calls)
	}
}

func TestTakeawayRoutesHonourTheAllowlist(t *testing.T) {
	fixture, fake := takeawayFixture(t)
	fixture.handler.opts.ProjectAllowlist = []string{"brain"}

	got := request(fixture, http.MethodGet, "/v1/takeaways", "", nil)
	rows := decodeBody(t, got.Body.String())["takeaways"].([]any)
	if got.Code != http.StatusOK || len(rows) != 2 || fake.lastList.ProjectID != "brain" {
		t.Fatalf("list = %d %v %+v", got.Code, rows, fake.lastList)
	}
	for _, row := range rows {
		if row.(map[string]any)["id"] == fakeOtherTakeawayID {
			t.Fatal("a takeaway outside the allowlist was served")
		}
	}
	feedback := request(fixture, http.MethodPost, "/v1/takeaways/"+fakeTakeawayID+"/feedback", `{"helpful":true}`, nil)
	if feedback.Code != http.StatusOK || fake.lastFeedback.ProjectID != "brain" {
		t.Fatalf("bound feedback = %d %+v", feedback.Code, fake.lastFeedback)
	}
	outside := request(fixture, http.MethodPost, "/v1/takeaways/"+fakeTakeawayID+"/status", `{"status":"accepted","project":"other"}`, nil)
	if outside.Code != http.StatusBadRequest {
		t.Fatalf("outside = %d", outside.Code)
	}
	fixture.handler.opts.ProjectAllowlist = []string{"brain", "other"}
	if got := request(fixture, http.MethodGet, "/v1/takeaways", "", nil); got.Code != http.StatusBadRequest {
		t.Fatalf("wide allowlist without project = %d", got.Code)
	}
}

func TestTakeawayRoutesUnavailableWithoutTheService(t *testing.T) {
	fixture := newFixture(t)
	for _, call := range [][2]string{{http.MethodGet, "/v1/takeaways"}, {http.MethodPost, "/v1/takeaways/" + fakeTakeawayID + "/status"}} {
		got := request(fixture, call[0], call[1], `{"status":"accepted"}`, nil)
		if code, _, _ := errorReason(t, got.Body.String()); got.Code != http.StatusInternalServerError || code != "unavailable" {
			t.Fatalf("%v = %d %s", call, got.Code, got.Body.String())
		}
	}
}

// The real use cases: an agent submit, then a person accepts through the API
// and a second accept is refused with a stable reason.
func TestTakeawayRoutesAgainstTheRealStore(t *testing.T) {
	// Arrange
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(ctx, domain.Project{ID: "brain", Name: "Brain", Kind: domain.ProjectKindOther}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode, cfg.DataDir = config.ModeLocal, dataDir
	application := app.New(cfg, app.Dependencies{Store: store, Sessions: store, Takeaways: store})
	result, err := application.SubmitReflection(ctx, app.ReflectSubmitOptions{
		ReflectionSessionRef: app.ReflectionSessionRef{ProjectID: "brain", SessionID: "native-1", Harness: "claude",
			Machine: func(string) (domain.Machine, error) { return domain.Machine{ID: sessionTestMachine}, nil }},
		Takeaways: []app.TakeawaySubmission{{Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling,
			Trigger:        "Running the Postgres integration packages of the store in parallel",
			Recommendation: "Run the Postgres store packages one at a time with go test -p 1",
			Evidence:       []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "abcdef1"}}}},
		Origin: domain.TakeawayOriginAgent,
	})
	if err != nil || len(result.Items) != 1 || result.Items[0].ID == "" {
		t.Fatalf("submit = %+v, %v", result, err)
	}
	id := result.Items[0].ID
	fixture := newFixture(t)
	fixture.handler.opts.Takeaways = application
	fixture.handler.opts.DataDir = dataDir

	// Act
	accepted := request(fixture, http.MethodPost, "/v1/takeaways/"+id+"/status", `{"status":"accepted","project":"brain"}`, nil)
	again := request(fixture, http.MethodPost, "/v1/takeaways/"+id+"/status", `{"status":"rejected","project":"brain"}`, nil)
	listed := request(fixture, http.MethodGet, "/v1/takeaways?project=brain&status=accepted", "", nil)

	// Assert
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", accepted.Code, accepted.Body.String())
	}
	row := decodeBody(t, accepted.Body.String())["takeaway"].(map[string]any)
	if row["status"] != "accepted" || row["reviewed"] != true || row["trust"] != "verified" || row["origin"] != "agent" {
		t.Fatalf("accepted row = %v", row)
	}
	if code, reason, _ := errorReason(t, again.Body.String()); again.Code != http.StatusBadRequest || code != "validation" || reason != "invalid_transition" {
		t.Fatalf("reject accepted = %d %s", again.Code, again.Body.String())
	}
	if rows := decodeBody(t, listed.Body.String())["takeaways"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != id {
		t.Fatalf("list = %s", listed.Body.String())
	}
}
