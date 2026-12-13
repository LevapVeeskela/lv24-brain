package exchange

// The contract of LvEF over the server API (POST /v1/export, POST /v1/import),
// shared by the server and the CLI client.

const (
	// ExportStatusTrailer is the HTTP trailer of an export response. It is
	// ExportComplete only when the archive was written to its end; any other
	// value (or no trailer) means the stream was cut and the archive must be
	// discarded, even when its bytes happen to look like a zip.
	ExportStatusTrailer = "X-Brain-Export-Status"
	// ExportRecordsTrailer carries the number of exported record lines.
	ExportRecordsTrailer = "X-Brain-Export-Records"
	// ExportComplete is the trailer value of a complete archive.
	ExportComplete = "complete"
	// ArchiveContentType is the media type of an archive.
	ArchiveContentType = "application/zip"
)

// Export scopes.
const (
	ExportScopeMe      = "me"
	ExportScopeOrg     = "org"
	ExportScopeUserPre = "user:"
)

// Import actions of one line.
const (
	ActionCreate    = "create"
	ActionUnchanged = "unchanged"
	ActionConflict  = "conflict"
	ActionRefused   = "refused"
)

// Reasons of a refused or unchanged line.
const (
	ReasonProjectMissing     = "project_missing"
	ReasonProjectNotWritable = "project_not_writable"
	ReasonKindNotSupported   = "kind_not_supported"
	ReasonInvalidRecord      = "invalid_record"
	ReasonSessionNotOwned    = "session_not_owned"
	ReasonOtherProject       = "id_in_other_project"
	ReasonEmptyState         = "empty_state"
)

// ImportCounts are the outcomes of the lines of one kind.
type ImportCounts struct {
	Created   int `json:"created"`
	Unchanged int `json:"unchanged"`
	Conflicts int `json:"conflicts"`
	Refused   int `json:"refused"`
}

// Add counts one line with action.
func (c *ImportCounts) Add(action string) {
	switch action {
	case ActionCreate:
		c.Created++
	case ActionUnchanged:
		c.Unchanged++
	case ActionConflict:
		c.Conflicts++
	default:
		c.Refused++
	}
}

// ProjectCounts are the outcomes of the project lines.
type ProjectCounts struct {
	Created  int `json:"created"`
	Existing int `json:"existing"`
	Refused  int `json:"refused"`
}

// ImportItem is one planned or applied line.
type ImportItem struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Action    string `json:"action"`
	Reason    string `json:"reason,omitempty"`
}

// ImportSummary is the result of POST /v1/import: in a dry run the plan
// (action create means "would create"), otherwise what was written.
type ImportSummary struct {
	DryRun bool `json:"dryRun"`
	// Complete is false when a write failed and the run stopped; the lines
	// before it stay written, and running the same archive again finishes
	// it (every written line is then unchanged).
	Complete   bool                     `json:"complete"`
	Visibility string                   `json:"visibility"`
	Projects   ProjectCounts            `json:"projects"`
	Kinds      map[string]*ImportCounts `json:"kinds"`
	Totals     ImportCounts             `json:"totals"`
	// Items lists the lines in archive order up to a cap; ItemsTruncated
	// is set when lines were left out (the counts cover all of them).
	Items          []ImportItem `json:"items"`
	ItemsTruncated bool         `json:"itemsTruncated,omitempty"`
	// DroppedFields lists, per kind, the record fields present in the
	// archive that the server does not store (they are not written and do
	// not take part in the unchanged/conflict comparison).
	DroppedFields map[string][]string `json:"droppedFields,omitempty"`
	// PlanHash (servers 0.34+) binds the plan to the archive: a SHA-256
	// over the archive bytes, the options and every project and line
	// decision. A dry run returns it; POST /v1/import?planHash= then
	// refuses with 409 plan_changed when the plan would differ, before it
	// writes anything. A complete real import returns the hash of what it
	// applied.
	PlanHash string `json:"planHash,omitempty"`
	// PlanChanged (servers 0.34+) is true on a bound real import whose
	// applied plan differs from ?planHash= although the check before it
	// passed: a concurrent write changed the plan in between. The import
	// was written as reported (no rollback); PlanHash is what it applied.
	PlanChanged bool `json:"planChanged,omitempty"`
}
