// Package takeawaysview is the snake_case takeaway row and the reflection
// submit shapes shared by the CLI JSON output, the MCP tool brain_reflect and
// the local API, so the surfaces cannot drift.
//
// The draft (Draft) is what a producer submits. It has no origin, reviewer,
// status, counter or trust field: those are trusted parameters the surface
// sets, so a decoder that rejects unknown fields refuses them at the boundary.
package takeawaysview

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

// Evidence is one cited record or commit.
type Evidence struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Helpful counts the feedback votes of later sessions.
type Helpful struct {
	Up   int `json:"up"`
	Down int `json:"down"`
}

// Row is one takeaway. Body is present only on a detail row.
type Row struct {
	ID             string     `json:"id"`
	ProjectID      string     `json:"project_id"`
	Polarity       string     `json:"polarity"`
	Category       string     `json:"category"`
	Scope          string     `json:"scope"`
	Status         string     `json:"status"`
	Trigger        string     `json:"trigger"`
	Recommendation string     `json:"recommendation"`
	Confidence     float64    `json:"confidence"`
	Seen           int        `json:"seen"`
	Helpful        Helpful    `json:"helpful"`
	Origin         string     `json:"origin"`
	Reviewed       bool       `json:"reviewed"`
	Trust          string     `json:"trust"`
	Session        string     `json:"session"`
	Harness        string     `json:"harness"`
	Model          string     `json:"model"`
	Evidence       []Evidence `json:"evidence"`
	ReinforcedBy   []string   `json:"reinforced_by"`
	CreatedAt      *string    `json:"created_at"`
	UpdatedAt      *string    `json:"updated_at"`
	Body           *string    `json:"body,omitempty"`
	Path           string     `json:"path"`
}

// Write is the single-takeaway envelope: {takeaway}.
type Write struct {
	Takeaway Row `json:"takeaway"`
}

// StoragePath is the stable logical path of a takeaway file, independent of
// the data directory and the machine's separator.
func StoragePath(t domain.Takeaway) string {
	if t.ProjectID == "" {
		return "global/takeaways/" + domain.TakeawayFileName(t.ID)
	}
	return "projects/" + t.ProjectID + "/takeaways/" + domain.TakeawayFileName(t.ID)
}

// RowOf renders one takeaway; withBody adds the body (detail views only).
func RowOf(t domain.Takeaway, withBody bool) Row {
	evidence := make([]Evidence, 0, len(t.Evidence))
	for _, item := range t.Evidence {
		evidence = append(evidence, Evidence{Kind: string(item.Kind), ID: item.ID})
	}
	reinforced := append([]string{}, t.ReinforcedBy...)
	row := Row{
		ID: t.ID, ProjectID: t.ProjectID, Polarity: string(t.Polarity), Category: string(t.Category),
		Scope: string(t.Scope), Status: string(t.Status), Trigger: t.Trigger, Recommendation: t.Recommendation,
		Confidence: t.Confidence, Seen: t.Seen, Helpful: Helpful{Up: t.Helpful.Up, Down: t.Helpful.Down},
		Origin: string(t.Origin), Reviewed: t.Reviewed, Trust: string(t.Trust), Session: t.Session,
		Harness: t.Harness, Model: t.Model, Evidence: evidence, ReinforcedBy: reinforced,
		CreatedAt: ideasview.Time(t.CreatedAt), UpdatedAt: ideasview.Time(t.UpdatedAt), Path: StoragePath(t),
	}
	if withBody {
		body := t.Body
		row.Body = &body
	}
	return row
}

// Rows renders list rows, without bodies.
func Rows(takeaways []domain.Takeaway) []Row {
	rows := make([]Row, 0, len(takeaways))
	for _, t := range takeaways {
		rows = append(rows, RowOf(t, false))
	}
	return rows
}

// List is one list of takeaways and the files the store skipped.
type List struct {
	Takeaways []Row               `json:"takeaways"`
	Problems  []ideasview.Problem `json:"problems"`
}

// Draft is one takeaway as a producer submits it (app.TakeawayDraftSchema).
// Polarity, category, scope and evidence kinds are passed through as text:
// the submit use case refuses an unknown value per item with a stable code.
type Draft struct {
	Polarity       string     `json:"polarity"`
	Category       string     `json:"category"`
	Scope          string     `json:"scope,omitempty"`
	Trigger        string     `json:"trigger"`
	Recommendation string     `json:"recommendation"`
	Confidence     float64    `json:"confidence,omitempty"`
	Evidence       []Evidence `json:"evidence"`
	Body           string     `json:"body,omitempty"`
}

// Submission converts a draft into the submit input of the use case.
func (d Draft) Submission() app.TakeawaySubmission {
	evidence := make([]domain.TakeawayEvidence, 0, len(d.Evidence))
	for _, item := range d.Evidence {
		evidence = append(evidence, domain.TakeawayEvidence{
			Kind: domain.TakeawayEvidenceKind(strings.TrimSpace(item.Kind)), ID: strings.TrimSpace(item.ID),
		})
	}
	return app.TakeawaySubmission{
		Polarity:       domain.TakeawayPolarity(strings.TrimSpace(d.Polarity)),
		Category:       domain.TakeawayCategory(strings.TrimSpace(d.Category)),
		Scope:          domain.TakeawayScope(strings.TrimSpace(d.Scope)),
		Trigger:        d.Trigger,
		Recommendation: d.Recommendation,
		Body:           d.Body,
		Confidence:     d.Confidence,
		Evidence:       evidence,
	}
}

// Submissions converts every draft, in order.
func Submissions(drafts []Draft) []app.TakeawaySubmission {
	out := make([]app.TakeawaySubmission, 0, len(drafts))
	for _, draft := range drafts {
		out = append(out, draft.Submission())
	}
	return out
}

// ItemRow is the result of one submitted takeaway, in input order (1-based).
type ItemRow struct {
	Index       int    `json:"index"`
	Status      string `json:"status"`
	ID          string `json:"id,omitempty"`
	Code        string `json:"code,omitempty"`
	Message     string `json:"message,omitempty"`
	Contradicts string `json:"contradicts,omitempty"`
}

// CodedMessage returns the stable code of err (see Code) and its message
// without the "(code)" suffix a call refusal carries, so a surface prints
// "<code>: <message>" once.
func CodedMessage(err error) (code, message string, ok bool) {
	code, ok = Code(err)
	if !ok {
		return "", "", false
	}
	return code, strings.TrimSuffix(err.Error(), " ("+code+")"), true
}

// Line renders an item the way every surface prints it: "created <id>",
// "reinforced <id>", "refused <code>: <message>", with "contradicts <id>"
// appended to a created item that contradicts a live takeaway.
func (r ItemRow) Line() string {
	switch r.Status {
	case string(app.ReflectItemRefused):
		line := "refused " + r.Code
		if r.Message != "" {
			line += ": " + r.Message
		}
		return line
	default:
		line := r.Status + " " + r.ID
		if r.Contradicts != "" {
			line += " contradicts " + r.Contradicts
		}
		return line
	}
}

// Submit is the answer of a reflection submit. Warning is set when every item
// was processed but a later step failed (an index update or the outcome
// write); the takeaways listed are stored.
type Submit struct {
	ProjectID      string    `json:"project_id"`
	SessionID      string    `json:"session_id"`
	Items          []ItemRow `json:"items"`
	Created        int       `json:"created"`
	Reinforced     int       `json:"reinforced"`
	Refused        int       `json:"refused"`
	OutcomeStored  bool      `json:"outcome_stored"`
	OutcomeSkipped string    `json:"outcome_skipped,omitempty"`
	Outcome        string    `json:"outcome,omitempty"`
	OutcomeNote    string    `json:"outcome_note,omitempty"`
	Warning        string    `json:"warning,omitempty"`
}

// SubmitOf renders a submit result.
func SubmitOf(result app.ReflectSubmitResult) Submit {
	out := Submit{
		ProjectID: result.ProjectID, SessionID: result.SessionID, Items: make([]ItemRow, 0, len(result.Items)),
		OutcomeStored: result.OutcomeStored, OutcomeSkipped: string(result.OutcomeSkipped),
		Outcome: string(result.Outcome), OutcomeNote: result.OutcomeNote,
	}
	for index, item := range result.Items {
		out.Items = append(out.Items, ItemRow{
			Index: index + 1, Status: string(item.Status), ID: item.ID, Code: string(item.Code),
			Message: item.Message, Contradicts: item.Contradicts,
		})
		switch item.Status {
		case app.ReflectItemCreated:
			out.Created++
		case app.ReflectItemReinforced:
			out.Reinforced++
		case app.ReflectItemRefused:
			out.Refused++
		}
	}
	return out
}

// Lines renders the submit answer: one line per item, then the outcome.
func (s Submit) Lines() []string {
	lines := make([]string, 0, len(s.Items)+2)
	for _, item := range s.Items {
		lines = append(lines, strconv.Itoa(item.Index)+". "+item.Line())
	}
	switch {
	case s.OutcomeStored:
		lines = append(lines, "outcome stored: "+s.Outcome)
	case s.OutcomeSkipped != "":
		lines = append(lines, "outcome not stored: "+s.OutcomeSkipped)
	}
	if s.Warning != "" {
		lines = append(lines, "warning: "+s.Warning)
	}
	return lines
}

// SubmitComplete reports whether a submit that returned an error still
// processed every item: the error is then a warning (the takeaways listed are
// stored) rather than a failed call. A call-level refusal has no project.
func SubmitComplete(result app.ReflectSubmitResult, items int) bool {
	return result.ProjectID != "" && len(result.Items) == items
}

// Feedback is the answer of a feedback vote.
type Feedback struct {
	ID        string  `json:"id"`
	ProjectID string  `json:"project_id"`
	Helpful   Helpful `json:"helpful"`
}

// FeedbackOf renders a feedback result.
func FeedbackOf(result app.TakeawayFeedbackResult) Feedback {
	return Feedback{ID: result.ID, ProjectID: result.ProjectID,
		Helpful: Helpful{Up: result.Helpful.Up, Down: result.Helpful.Down}}
}

// Status is the answer of a status change.
type Status struct {
	Takeaway Row    `json:"takeaway"`
	Previous string `json:"previous"`
	Reason   string `json:"reason,omitempty"`
	// Warning is set when the change is stored but a later step (the journal
	// line) failed.
	Warning string `json:"warning,omitempty"`
}

// StatusOf renders a status change.
func StatusOf(result app.TakeawayStatusResult) Status {
	return Status{Takeaway: RowOf(result.Takeaway, false), Previous: string(result.Previous), Reason: result.Reason}
}

// Filters normalises the list filters of every surface the same way: trimmed
// and lower case. An unknown value is left for the use case to refuse.
func Filters(polarity, status, scope string) (domain.TakeawayPolarity, domain.TakeawayStatus, domain.TakeawayScope) {
	norm := func(value string) string { return strings.ToLower(strings.TrimSpace(value)) }
	return domain.TakeawayPolarity(norm(polarity)), domain.TakeawayStatus(norm(status)), domain.TakeawayScope(norm(scope))
}

// Promote is the answer of a promotion.
type Promote struct {
	Takeaway Row    `json:"takeaway"`
	SourceID string `json:"source_id"`
	Created  bool   `json:"created"`
	Accepted bool   `json:"accepted"`
}

// PromoteOf renders a promotion.
func PromoteOf(result app.TakeawayPromoteResult) Promote {
	return Promote{Takeaway: RowOf(result.Takeaway, false), SourceID: result.SourceID,
		Created: result.Created, Accepted: result.Accepted}
}

// Code returns the stable reflection or takeaway code of err: a call-level
// reflection refusal (app.ReflectCallError) or a takeaway error code
// (domain.TakeawayError, including the app-level review codes). ok is false
// for any other error.
func Code(err error) (string, bool) {
	var call *app.ReflectCallError
	if errors.As(err, &call) {
		return string(call.Code), true
	}
	if code, ok := domain.TakeawayErrorCodeOf(err); ok {
		return string(code), true
	}
	return "", false
}

// Line renders one list line: id, status, polarity, scope, counters,
// then the trigger and recommendation.
func Line(t domain.Takeaway) string {
	verb := "do"
	if t.Polarity == domain.TakeawayNegative {
		verb = "avoid"
	}
	return fmt.Sprintf("%s [%s] %s %s, seen %d, helpful +%d/-%d: %s: %s -> %s", t.ID, t.Status, t.Polarity,
		t.Scope, t.Seen, t.Helpful.Up, t.Helpful.Down, verb, t.Trigger, t.Recommendation)
}

// PackText renders a reflection pack as text: the counts, the evidence ids,
// the rubric and the schema a submit must follow, then the surface's next
// step.
func PackText(projectID string, pack app.ReflectionPack, next string) string {
	var b strings.Builder
	if pack.SessionFound && pack.Session != nil {
		fmt.Fprintf(&b, "reflection pack of %s (%s, %s, tools %d, errors %d)\n", pack.Session.ID, projectID,
			pack.Session.Harness, pack.Session.Counters.ToolCalls, pack.Session.Counters.ToolErrors)
	} else {
		fmt.Fprintf(&b, "no session record found in %s: cite records or commits as evidence\n", projectID)
	}
	fmt.Fprintf(&b, "records: %d of %d\n", len(pack.Records), pack.RecordsTotal)
	for _, record := range pack.Records {
		fmt.Fprintf(&b, "- %s %s (%s): %s\n", record.Kind, record.ID, record.Match, record.Title)
	}
	fmt.Fprintf(&b, "failed tool calls: %d of %d\n", len(pack.FailedCalls), pack.FailedCallsTotal)
	for _, call := range pack.FailedCalls {
		fmt.Fprintf(&b, "- %s %s\n", call.Tool, call.Target)
	}
	fmt.Fprintf(&b, "commits: %d of %d\n", len(pack.Commits), pack.CommitsTotal)
	for _, commit := range pack.Commits {
		fmt.Fprintf(&b, "- %s %s\n", commit.Head, commit.Subject)
	}
	for _, line := range pack.DecisionLines {
		fmt.Fprintf(&b, "- %s\n", line)
	}
	fmt.Fprintf(&b, "rubric %d (at most %d takeaways):\n%s\n", pack.RubricVersion, pack.Limits.MaxPerSession, pack.Rubric)
	fmt.Fprintf(&b, "takeaway schema:\n%s\n", pack.Schema)
	b.WriteString(next)
	return b.String()
}
