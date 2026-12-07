// Package sessionsview is the snake_case session row shared by the CLI JSON
// output, the MCP tool brain_session and the local API, so the surfaces
// cannot drift. A row never carries event text: the event log is rendered
// separately (EventRow) and only by the surfaces that serve it.
package sessionsview

import (
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

// Row is one session record. Summary (the handoff summary) is present only on
// a detail row.
type Row struct {
	ID            string   `json:"id"`
	ProjectID     string   `json:"project_id"`
	Harness       string   `json:"harness"`
	Session       string   `json:"session"`
	Machine       string   `json:"machine"`
	MachineID     string   `json:"machine_id"`
	User          string   `json:"user"`
	Status        string   `json:"status"`
	StartedAt     *string  `json:"started_at"`
	EndedAt       *string  `json:"ended_at"`
	EndReason     string   `json:"end_reason"`
	Git           Git      `json:"git"`
	Counters      Counters `json:"counters"`
	Model         string   `json:"model"`
	Capture       string   `json:"capture"`
	Outcome       string   `json:"outcome"`
	OutcomeNote   string   `json:"outcome_note,omitempty"`
	SchemaVersion int      `json:"schema_version"`
	UpdatedAt     *string  `json:"updated_at"`
	Summary       *string  `json:"summary,omitempty"`
	Path          string   `json:"path"`
}

// Git is the git range of a session.
type Git struct {
	Branch    string `json:"branch"`
	HeadStart string `json:"head_start"`
	HeadEnd   string `json:"head_end"`
	Commits   int    `json:"commits"`
}

// Counters are the event counters of a session.
type Counters struct {
	Prompts        int `json:"prompts"`
	ToolCalls      int `json:"tool_calls"`
	ToolErrors     int `json:"tool_errors"`
	FilesTouched   int `json:"files_touched"`
	Compactions    int `json:"compactions"`
	Subagents      int `json:"subagents"`
	RecordsWritten int `json:"records_written"`
}

// Write is the single-session envelope: {session}.
type Write struct {
	Session Row `json:"session"`
}

// EventRow is one stored event of a session log. Text, target and output are
// present only when the capture level of the session stored them.
type EventRow struct {
	At         *string `json:"at"`
	Kind       string  `json:"kind"`
	N          int     `json:"n,omitempty"`
	Chars      int     `json:"chars,omitempty"`
	Hash       string  `json:"hash,omitempty"`
	Text       string  `json:"text,omitempty"`
	Tool       string  `json:"tool,omitempty"`
	Target     string  `json:"target,omitempty"`
	OK         *bool   `json:"ok,omitempty"`
	DurationMS int64   `json:"duration_ms,omitempty"`
	Output     string  `json:"output,omitempty"`
	Trigger    string  `json:"trigger,omitempty"`
}

// StoragePath is the stable logical path of a session file, independent of
// the data directory and the machine's separator.
func StoragePath(session domain.Session) string {
	return "projects/" + session.ProjectID + "/sessions/" + domain.SessionFileName(session.ID)
}

// RowOf renders one session. Timestamps are RFC3339 UTC like the idea row; a
// session that has not ended has ended_at null.
func RowOf(session domain.Session, withSummary bool) Row {
	var summary *string
	if withSummary {
		text := session.Summary
		summary = &text
	}
	return Row{
		ID:        session.ID,
		ProjectID: session.ProjectID,
		Harness:   session.Harness,
		Session:   session.NativeID,
		Machine:   session.Machine,
		MachineID: session.MachineID,
		User:      session.User,
		Status:    string(session.Status),
		StartedAt: ideasview.Time(session.StartedAt),
		EndedAt:   ideasview.Time(session.EndedAt),
		EndReason: string(session.EndReason),
		Git: Git{
			Branch: session.Git.Branch, HeadStart: session.Git.HeadStart,
			HeadEnd: session.Git.HeadEnd, Commits: session.Git.Commits,
		},
		Counters: Counters{
			Prompts: session.Counters.Prompts, ToolCalls: session.Counters.ToolCalls,
			ToolErrors: session.Counters.ToolErrors, FilesTouched: session.Counters.FilesTouched,
			Compactions: session.Counters.Compactions, Subagents: session.Counters.Subagents,
			RecordsWritten: session.Counters.RecordsWritten,
		},
		Model:         session.Model,
		Capture:       string(session.Capture),
		Outcome:       session.Outcome,
		OutcomeNote:   session.OutcomeNote,
		SchemaVersion: session.SchemaVersion,
		UpdatedAt:     ideasview.Time(session.UpdatedAt),
		Summary:       summary,
		Path:          StoragePath(session),
	}
}

// Rows renders a page of sessions without summaries.
func Rows(sessions []domain.Session) []Row {
	rows := make([]Row, 0, len(sessions))
	for _, session := range sessions {
		rows = append(rows, RowOf(session, false))
	}
	return rows
}

// EventRowOf renders one stored event as it is: the log already holds only
// what the capture level allowed, redacted.
func EventRowOf(event domain.SessionEvent) EventRow {
	var ok *bool
	if event.OK != nil {
		value := *event.OK
		ok = &value
	}
	return EventRow{
		At: ideasview.Time(event.At), Kind: string(event.Kind), N: event.N, Chars: event.Chars,
		Hash: event.Hash, Text: event.Text, Tool: event.Tool, Target: event.Target, OK: ok,
		DurationMS: event.DurationMS, Output: event.Output, Trigger: event.Trigger,
	}
}

// EventRows renders stored events in append order.
func EventRows(events []domain.SessionEvent) []EventRow {
	rows := make([]EventRow, 0, len(events))
	for _, event := range events {
		rows = append(rows, EventRowOf(event))
	}
	return rows
}
