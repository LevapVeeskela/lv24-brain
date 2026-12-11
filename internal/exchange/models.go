package exchange

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

const (
	FormatName    = "lv24-exchange"
	FormatVersion = "2.0"
	// MinFormatVersion is the oldest bundle this build still imports.
	MinFormatVersion = "1.0"
	EntryVersion     = 2
)

// Source is the store capability required by the exchange package.
type Source interface {
	ports.Store
	ListNotes(ctx context.Context, projectID string) ([]domain.Note, error)
	ListDecisions(ctx context.Context, projectID string) ([]domain.Decision, error)
	ListAttempts(ctx context.Context, projectID string) ([]domain.Attempt, error)
	ListHandoffs(ctx context.Context, projectID string) ([]domain.Handoff, error)
}

// FileEntry describes one file in the bundle.
type FileEntry struct {
	Path    string `json:"path"`
	Bytes   int    `json:"bytes"`
	SHA256  string `json:"sha256"`
	Entries int    `json:"entries"`
}

// Manifest describes a bundle.
type Manifest struct {
	Format        string `json:"format"`
	FormatVersion string `json:"formatVersion"`
	Version       string `json:"version,omitempty"`
	Spec          string `json:"spec,omitempty"`
	Generator     struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Profile string `json:"profile"`
	} `json:"generator"`
	CreatedAt string `json:"createdAt"`
	Source    struct {
		System string `json:"system"`
	} `json:"source"`
	Scope struct {
		Projects []string `json:"projects"`
		Kinds    []string `json:"kinds"`
		// Omitted lists record kinds the source holds that the format
		// cannot carry yet (a server export: relations, takeaways,
		// proposals). Absent in a local export.
		Omitted []string `json:"omittedKinds,omitempty"`
	} `json:"scope"`
	Layout struct {
		Compression string `json:"compression"`
	} `json:"layout"`
	Counts struct {
		Projects int `json:"projects"`
		Records  int `json:"records"`
	} `json:"counts"`
	Files []FileEntry `json:"files"`
	// Scrub is the scrub report of a bundle exported with --scrub: counts per
	// detector, record kind and field, never the replaced text. Absent on a
	// default export.
	Scrub *scrub.Report `json:"scrub,omitempty"`
}

// RecordEntry is one curated record line.
type RecordEntry struct {
	V              int                   `json:"v"`
	Key            string                `json:"key"`
	ProjectID      string                `json:"projectId"`
	Kind           string                `json:"kind"`
	ID             string                `json:"id"`
	Title          string                `json:"title,omitempty"`
	Body           string                `json:"body,omitempty"`
	Tags           []string              `json:"tags,omitempty"`
	Permalink      string                `json:"permalink,omitempty"`
	Source         *domain.SourceRef     `json:"source,omitempty"`
	Provenance     domain.Provenance     `json:"provenance,omitempty"`
	Validity       domain.Validity       `json:"validity,omitempty"`
	MergeInfo      domain.MergeInfo      `json:"mergeInfo,omitempty"`
	Taxonomy       domain.Taxonomy       `json:"taxonomy,omitempty"`
	TopicHistory   domain.TopicHistory   `json:"topicHistory,omitempty"`
	Relations      domain.RelationList   `json:"relations,omitempty"`
	ReviewSchedule domain.ReviewSchedule `json:"reviewSchedule,omitempty"`
	Pinned         bool                  `json:"pinned,omitempty"`
	CreatedAt      time.Time             `json:"createdAt,omitzero"`
	UpdatedAt      time.Time             `json:"updatedAt,omitzero"`
	// Decision fields
	Status       domain.DecisionStatus `json:"status,omitempty"`
	Context      string                `json:"context,omitempty"`
	Alternatives []string              `json:"alternatives,omitempty"`
	Consequences []string              `json:"consequences,omitempty"`
	Evidence     []string              `json:"evidence,omitempty"`
	Paths        []string              `json:"paths,omitempty"`
	// Attempt fields
	Hypothesis string `json:"hypothesis,omitempty"`
	Result     string `json:"result,omitempty"`
	Reason     string `json:"reason,omitempty"`
	// Handoff fields
	Summary    string `json:"summary,omitempty"`
	GitContext string `json:"gitContext,omitempty"`
	NextAction string `json:"nextAction,omitempty"`
	// State fields
	Goal          string    `json:"goal,omitempty"`
	Active        []string  `json:"active,omitempty"`
	Blocked       []string  `json:"blocked,omitempty"`
	OpenQuestions []string  `json:"openQuestions,omitempty"`
	FreshUntil    time.Time `json:"freshUntil,omitzero"`
	// Idea and Memo carry the kind-specific fields of an opt-in idea or memo
	// line. They are nil (and omitted) on every other kind, so the content
	// hash of existing kinds is unchanged.
	Idea *IdeaFields `json:"idea,omitempty"`
	Memo *MemoFields `json:"memo,omitempty"`
	// Session carries the fields of an opt-in session record line; its
	// summary travels in Summary. Event logs and transcripts are never part
	// of a bundle.
	Session     *SessionFields `json:"session,omitempty"`
	ContentHash string         `json:"contentHash"`
}

// IdeaFields are the planning fields of an exported idea.
type IdeaFields struct {
	Status              domain.IdeaStatus   `json:"status"`
	Priority            domain.IdeaPriority `json:"priority,omitempty"`
	DueAt               *time.Time          `json:"dueAt,omitempty"`
	DueDate             string              `json:"dueDate,omitempty"`
	RemindBeforeMinutes *int                `json:"remindBeforeMinutes,omitempty"`
	CompletionNote      string              `json:"completionNote,omitempty"`
	CompletedAt         *time.Time          `json:"completedAt,omitempty"`
	Source              *domain.IdeaSource  `json:"source,omitempty"`
}

// MemoFields are the authorship and anchor fields of an exported memo.
type MemoFields struct {
	Author    domain.MemoAuthor `json:"author"`
	UpdatedBy domain.MemoAuthor `json:"updatedBy,omitempty"`
	Harness   string            `json:"harness,omitempty"`
	Source    domain.MemoSource `json:"source"`
	Links     domain.MemoLinks  `json:"links"`
}

// SessionFields are the fields of an exported session record. The record
// only: the machine-local event log and transcripts are never exported.
type SessionFields struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Harness       string                  `json:"harness"`
	NativeID      string                  `json:"nativeId"`
	Machine       string                  `json:"machine"`
	MachineID     string                  `json:"machineId"`
	User          string                  `json:"user,omitempty"`
	Status        domain.SessionStatus    `json:"status"`
	StartedAt     time.Time               `json:"startedAt"`
	EndedAt       time.Time               `json:"endedAt,omitzero"`
	EndReason     domain.SessionEndReason `json:"endReason,omitempty"`
	Git           domain.SessionGit       `json:"git"`
	Counters      domain.SessionCounters  `json:"counters"`
	Model         string                  `json:"model,omitempty"`
	Capture       domain.CaptureLevel     `json:"capture"`
	Outcome       string                  `json:"outcome,omitempty"`
	OutcomeNote   string                  `json:"outcomeNote,omitempty"`
}

// ProjectEntry is one project line.
type ProjectEntry struct {
	V             int                `json:"v"`
	Key           string             `json:"key,omitempty"`
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Paths         []string           `json:"paths,omitempty"`
	Aliases       []string           `json:"aliases,omitempty"`
	Kind          domain.ProjectKind `json:"kind"`
	RepoURL       string             `json:"repoUrl,omitempty"`
	DefaultBranch string             `json:"defaultBranch,omitempty"`
	// PathProvenance is the machine id that registered each checkout path.
	// Registries written before path provenance have no key and import as a
	// project without owners.
	PathProvenance map[string]string `json:"path_provenance,omitempty"`
	// Pinned is written on every v2 project line so a bundle always carries the
	// key, even though the registry has no project-level pin yet.
	Pinned    bool      `json:"pinned"`
	CreatedAt time.Time `json:"createdAt,omitzero"`
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
}

// TombstoneEntry placeholder.
type TombstoneEntry struct {
	V         int       `json:"v"`
	Entity    string    `json:"entity"`
	Key       string    `json:"key"`
	ProjectID string    `json:"projectId"`
	DeletedAt time.Time `json:"deletedAt,omitzero"`
}

// ImportReport summarizes an import.
type ImportReport struct {
	Created     int      `json:"created"`
	Unchanged   int      `json:"unchanged"`
	Conflicts   int      `json:"conflicts"`
	Quarantined int      `json:"quarantined"`
	Skipped     int      `json:"skipped"`
	Projects    int      `json:"projects"`
	ConflictIDs []string `json:"conflictIds,omitempty"`
	SkippedIDs  []string `json:"skippedIds,omitempty"`
}

// ExportOptions controls export.
type ExportOptions struct {
	Out     string
	Project string
	Since   time.Time
	JSON    bool
	// IncludeMemos and IncludeIdeas add the personal kinds a default export
	// leaves out (ports.RetrievalExcludedKinds). Both default to off.
	IncludeMemos bool
	IncludeIdeas bool
	// IncludeSessions adds the session records (opt-in like memos). Event
	// logs and transcripts are never exported.
	IncludeSessions bool
	// Scrub, when set, replaces credentials and personal data in every
	// exported text (brain export --scrub). Nil keeps the default export,
	// which must round-trip and is byte-for-byte unchanged.
	Scrub *scrub.Options
}

// ImportOptions controls import.
type ImportOptions struct {
	From           string
	DryRun         bool
	JSON           bool
	CreateProjects bool
}

// Lister interface alias for ports.
var _ = ports.Store(nil)

// helpers
func normalizeLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}

func recordKey(projectID, kind, id string) string {
	h := sha256.Sum256([]byte(projectID + "\x00" + kind + "\x00" + id))
	return "sha256:" + hex.EncodeToString(h[:])
}

func contentHashOf(e RecordEntry) string {
	e.ContentHash = ""
	// normalize text fields
	e.Body = normalizeLF(e.Body)
	e.Title = normalizeLF(e.Title)
	b, _ := json.Marshal(e)
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// Project key
func projectKey(id string) string {
	h := sha256.Sum256([]byte(id))
	return "sha256:" + hex.EncodeToString(h[:])
}

func nowUTC() time.Time { return time.Now().UTC() }

// MarshalLine marshals a value to one JSON line.
func MarshalLine(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ValidateManifestVersion checks the major version. v1 bundles stay readable;
// v2 adds path provenance, pin state and per-entry revisions.
func ValidateManifestVersion(v string) error {
	if v == "" {
		return fmt.Errorf("missing format version")
	}
	major := v
	if i := strings.IndexByte(v, '.'); i >= 0 {
		major = v[:i]
	}
	switch major {
	case "1", "2":
		return nil
	default:
		return fmt.Errorf("unsupported format version %s (want 1.x or 2.x)", v)
	}
}

// contentHashAt recomputes an entry's content hash as the given bundle version
// defines it. A v1 entry has no pinned key, so pin state is not part of its
// hash; without this a v1 bundle would look changed after one import.
func contentHashAt(e RecordEntry, version int) string {
	if version < 2 {
		e.Pinned = false
		e.V = 1
	}
	return contentHashOf(e)
}

// sameImportedContent reports whether the stored record existing already
// holds the content of the bundle line re. The bundle's hash is the fast path.
// Ideas and memos are stored with whole-second created_at and updated_at, so a
// line with a sub-second timestamp (an older or hand-written file) is compared
// again with both sides truncated to whole seconds: re-importing it is
// unchanged, not a conflict.
func sameImportedContent(existing, re RecordEntry) bool {
	version := entryVersion(re.V)
	if contentHashAt(existing, version) == re.ContentHash {
		return true
	}
	if !isOptInKind(re.Kind) {
		return false
	}
	if re.Kind == ports.RecordSession {
		existing, re = withoutStoreRevision(existing), withoutStoreRevision(re)
	}
	return contentHashAt(wholeSecondTimestamps(existing), version) == contentHashAt(wholeSecondTimestamps(re), version)
}

// wholeSecondTimestamps truncates created_at and updated_at the way the idea
// and memo stores do on write.
func wholeSecondTimestamps(e RecordEntry) RecordEntry {
	e.CreatedAt = e.CreatedAt.Truncate(time.Second)
	e.UpdatedAt = e.UpdatedAt.Truncate(time.Second)
	return e
}

func entryVersion(v int) int {
	if v <= 0 {
		return 1
	}
	return v
}
