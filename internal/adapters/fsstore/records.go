package fsstore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
)

const (
	noteMarkerPrefix = "<!-- brain:note "
	noteMarkerSuffix = " -->"
)

type noteFileFrontmatter struct {
	markdown.Frontmatter `yaml:",inline"`
	Date                 string `yaml:"date,omitempty"`
}

// provenanceFrontmatter is the on-disk form of domain.Provenance, shared by
// record frontmatter and note markers. A nil Reviewed means the key was
// absent: the record predates provenance and is reviewed by default. Only an
// unreviewed record writes reviewed: false, and only a non-default trust level
// writes trust. The attribution pair is written only when the harness supplied
// it, so legacy and human records keep a clean frontmatter.
type provenanceFrontmatter struct {
	Origin      string `yaml:"origin,omitempty" json:"origin,omitempty"`
	Reviewed    *bool  `yaml:"reviewed,omitempty" json:"reviewed,omitempty"`
	Trust       string `yaml:"trust,omitempty" json:"trust,omitempty"`
	Session     string `yaml:"session,omitempty" json:"session,omitempty"`
	Harness     string `yaml:"harness,omitempty" json:"harness,omitempty"`
	LastSession string `yaml:"last_session,omitempty" json:"lastSession,omitempty"`
	LastHarness string `yaml:"last_harness,omitempty" json:"lastHarness,omitempty"`
}

func provenanceToFrontmatter(provenance domain.Provenance) provenanceFrontmatter {
	provenance = provenance.Normalized()
	out := provenanceFrontmatter{
		Origin:      string(provenance.Origin),
		Session:     provenance.Session,
		Harness:     provenance.Harness,
		LastSession: provenance.LastSession,
		LastHarness: provenance.LastHarness,
	}
	if provenance.Trust != domain.TrustVerified {
		out.Trust = string(provenance.Trust)
	}
	if !provenance.Reviewed {
		reviewed := false
		out.Reviewed = &reviewed
	}
	return out
}

func provenanceFromFrontmatter(provenance provenanceFrontmatter) domain.Provenance {
	reviewed := true
	if provenance.Reviewed != nil {
		reviewed = *provenance.Reviewed
	}
	origin := domain.Origin(provenance.Origin)
	if origin == "" {
		origin = domain.OriginHuman
	}
	trust := domain.Trust(provenance.Trust)
	if trust == "" {
		trust = domain.TrustVerified
	}
	return domain.Provenance{
		Origin: origin, Reviewed: reviewed, Trust: trust,
		Session: provenance.Session, Harness: provenance.Harness,
		LastSession: provenance.LastSession, LastHarness: provenance.LastHarness,
	}
}

type noteMetadata struct {
	provenanceFrontmatter
	validityFrontmatter
	relationsFrontmatter
	mergeFrontmatter
	reviewFrontmatter
	taxonomyFrontmatter
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	Tags      []string          `json:"tags,omitempty"`
	Pinned    bool              `json:"pinned,omitempty"`
	Permalink string            `json:"permalink,omitempty"`
	Source    *domain.SourceRef `json:"source,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

type decisionFrontmatter struct {
	markdown.Frontmatter  `yaml:",inline"`
	provenanceFrontmatter `yaml:",inline"`
	validityFrontmatter   `yaml:",inline"`
	relationsFrontmatter  `yaml:",inline"`
	mergeFrontmatter      `yaml:",inline"`
	reviewFrontmatter     `yaml:",inline"`
	taxonomyFrontmatter   `yaml:",inline"`
	ID                    string                `yaml:"id,omitempty"`
	Title                 string                `yaml:"title,omitempty"`
	Status                domain.DecisionStatus `yaml:"status,omitempty"`
	Pinned                bool                  `yaml:"pinned,omitempty"`
	Source                *sourceRefFrontmatter `yaml:"source,omitempty"`
	CreatedAt             time.Time             `yaml:"created_at,omitempty"`
}

type attemptFrontmatter struct {
	markdown.Frontmatter  `yaml:",inline"`
	provenanceFrontmatter `yaml:",inline"`
	validityFrontmatter   `yaml:",inline"`
	relationsFrontmatter  `yaml:",inline"`
	mergeFrontmatter      `yaml:",inline"`
	reviewFrontmatter     `yaml:",inline"`
	taxonomyFrontmatter   `yaml:",inline"`
	ID                    string                `yaml:"id,omitempty"`
	Title                 string                `yaml:"title,omitempty"`
	Pinned                bool                  `yaml:"pinned,omitempty"`
	Source                *sourceRefFrontmatter `yaml:"source,omitempty"`
	CreatedAt             time.Time             `yaml:"created_at,omitempty"`
}

// validityFrontmatter is the on-disk form of domain.Validity. Times are RFC
// 3339 strings so an unset time is omitted instead of encoded as year 1. Only
// non-default values are written, so a record that became current at its
// created_at keeps a clean frontmatter and old files stay readable.
type validityFrontmatter struct {
	ValidFrom    string  `yaml:"valid_from,omitempty" json:"valid_from,omitempty"`
	ValidTo      string  `yaml:"valid_to,omitempty" json:"valid_to,omitempty"`
	SupersededBy string  `yaml:"superseded_by,omitempty" json:"superseded_by,omitempty"`
	Supersedes   string  `yaml:"supersedes,omitempty" json:"supersedes,omitempty"`
	Confidence   float64 `yaml:"confidence,omitempty" json:"confidence,omitempty"`
}

func validityToFrontmatter(validity domain.Validity, createdAt time.Time) validityFrontmatter {
	out := validityFrontmatter{
		SupersededBy: strings.TrimSpace(validity.SupersededBy),
		Supersedes:   strings.TrimSpace(validity.Supersedes),
		Confidence:   validity.Confidence,
	}
	from := validity.EffectiveFrom(createdAt)
	if !from.IsZero() && !from.Equal(createdAt) {
		out.ValidFrom = formatItemTime(from)
	}
	if !validity.ValidTo.IsZero() {
		out.ValidTo = formatItemTime(validity.ValidTo)
	}
	return out
}

// validityFromFrontmatter reads the validity fields. A missing valid_from
// defaults to created_at, which is the behavior of every record written before
// validity existed. A present but unparseable timestamp is an error: silently
// defaulting it could make a superseded record look current.
func validityFromFrontmatter(validity validityFrontmatter, createdAt time.Time) (domain.Validity, error) {
	from, err := parseValidityTime("valid_from", validity.ValidFrom)
	if err != nil {
		return domain.Validity{}, err
	}
	if from.IsZero() {
		from = createdAt
	}
	to, err := parseValidityTime("valid_to", validity.ValidTo)
	if err != nil {
		return domain.Validity{}, err
	}
	return domain.Validity{
		ValidFrom:    from,
		ValidTo:      to,
		SupersededBy: strings.TrimSpace(validity.SupersededBy),
		Supersedes:   strings.TrimSpace(validity.Supersedes),
		Confidence:   validity.Confidence,
	}, nil
}

func parseValidityTime(field, raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, nil
	}
	at := parseOptionalTime(raw)
	if at.IsZero() {
		return time.Time{}, domain.NewValidationError(field, fmt.Sprintf("%q is not a timestamp", raw))
	}
	return at, nil
}

// reviewFrontmatter is the on-disk form of domain.ReviewSchedule. Times are
// RFC 3339 strings so an unset date is omitted instead of encoded as year 1;
// the note marker uses the same JSON keys.
type reviewFrontmatter struct {
	ReviewAfter string `yaml:"review_after,omitempty" json:"review_after,omitempty"`
	ReviewedAt  string `yaml:"reviewed_at,omitempty" json:"reviewed_at,omitempty"`
}

func reviewToFrontmatter(schedule domain.ReviewSchedule) reviewFrontmatter {
	out := reviewFrontmatter{
		ReviewAfter: formatItemTime(schedule.ReviewAfter),
		ReviewedAt:  formatItemTime(schedule.ReviewedAt),
	}
	return out
}

// reviewFromFrontmatter reads the review dates. A present but unparseable date
// is an error: defaulting it would make an overdue record look fresh.
func reviewFromFrontmatter(review reviewFrontmatter) (domain.ReviewSchedule, error) {
	after, err := parseValidityTime("review_after", review.ReviewAfter)
	if err != nil {
		return domain.ReviewSchedule{}, err
	}
	reviewed, err := parseValidityTime("reviewed_at", review.ReviewedAt)
	if err != nil {
		return domain.ReviewSchedule{}, err
	}
	return domain.ReviewSchedule{ReviewAfter: after, ReviewedAt: reviewed}, nil
}

// sourceRefFrontmatter is the on-disk form of domain.SourceRef. Times are
// RFC 3339 strings so a zero observation time is omitted rather than encoded
// as year 1.
type sourceRefFrontmatter struct {
	ProjectID    string  `yaml:"project_id,omitempty"`
	ConnectionID string  `yaml:"connection_id,omitempty"`
	ItemKey      string  `yaml:"item_key,omitempty"`
	ExternalID   string  `yaml:"external_id,omitempty"`
	URL          string  `yaml:"url,omitempty"`
	Session      string  `yaml:"session,omitempty"`
	ObservedAt   string  `yaml:"observed_at,omitempty"`
	ProposalID   string  `yaml:"proposal_id,omitempty"`
	Confidence   float64 `yaml:"confidence,omitempty"`
	// ExternalIDs is the list of further origins; omitted when empty, so a
	// record without one is written exactly as before the list existed.
	ExternalIDs []externalOriginFrontmatter `yaml:"external_ids,omitempty"`
}

// externalOriginFrontmatter is the on-disk form of domain.ExternalOrigin.
// first_seen is an RFC 3339 string and is omitted when unknown.
type externalOriginFrontmatter struct {
	System    string `yaml:"system"`
	ID        string `yaml:"id"`
	FirstSeen string `yaml:"first_seen,omitempty"`
}

func externalOriginsToFrontmatter(origins []domain.ExternalOrigin) []externalOriginFrontmatter {
	if len(origins) == 0 {
		return nil
	}
	out := make([]externalOriginFrontmatter, len(origins))
	for i, origin := range origins {
		out[i] = externalOriginFrontmatter{
			System:    origin.System,
			ID:        origin.ID,
			FirstSeen: formatItemTime(domain.NormalizeOriginTime(origin.FirstSeen)),
		}
	}
	return out
}

// externalOriginsFromFrontmatter reads the origin list. Unlike observed_at, an
// unparseable first_seen is an error: the list is identity data and a
// hand-edited mistake must surface as a problem with the file path.
func externalOriginsFromFrontmatter(origins []externalOriginFrontmatter) ([]domain.ExternalOrigin, error) {
	if len(origins) == 0 {
		return nil, nil
	}
	out := make([]domain.ExternalOrigin, len(origins))
	for i, origin := range origins {
		firstSeen, err := parseValidityTime(fmt.Sprintf("source.external_ids[%d].first_seen", i), origin.FirstSeen)
		if err != nil {
			return nil, err
		}
		out[i] = domain.ExternalOrigin{
			System:    strings.TrimSpace(origin.System),
			ID:        origin.ID,
			FirstSeen: domain.NormalizeOriginTime(firstSeen),
		}
	}
	return out, nil
}

func sourceRefToFrontmatter(source *domain.SourceRef) *sourceRefFrontmatter {
	if source == nil {
		return nil
	}
	return &sourceRefFrontmatter{
		ProjectID:    source.ProjectID,
		ConnectionID: source.ConnectionID,
		ItemKey:      source.ItemKey,
		ExternalID:   source.ExternalID,
		URL:          source.URL,
		Session:      source.Session,
		ObservedAt:   formatItemTime(source.ObservedAt),
		ProposalID:   source.ProposalID,
		Confidence:   source.Confidence,
		ExternalIDs:  externalOriginsToFrontmatter(source.ExternalIDs),
	}
}

func sourceRefFromFrontmatter(source *sourceRefFrontmatter) (*domain.SourceRef, error) {
	if source == nil {
		return nil, nil
	}
	// observed_at is informational: a hand-edited or legacy timestamp must
	// never hide the record it belongs to.
	observedAt := parseOptionalTime(source.ObservedAt)
	externalIDs, err := externalOriginsFromFrontmatter(source.ExternalIDs)
	if err != nil {
		return nil, err
	}
	return &domain.SourceRef{
		ProjectID:    source.ProjectID,
		ConnectionID: source.ConnectionID,
		ItemKey:      source.ItemKey,
		ExternalID:   source.ExternalID,
		URL:          source.URL,
		Session:      strings.TrimSpace(source.Session),
		ObservedAt:   observedAt,
		ProposalID:   source.ProposalID,
		Confidence:   source.Confidence,
		ExternalIDs:  externalIDs,
	}, nil
}

// normalizeSourceOrigins renders the first-seen instants of the origin list in
// UTC whole seconds, like the YAML reader does, so a hand-edited note marker
// with an offset or fractional seconds reads instead of turning the whole
// daily notes file into a problem.
func normalizeSourceOrigins(source *domain.SourceRef) *domain.SourceRef {
	if source == nil {
		return nil
	}
	for i := range source.ExternalIDs {
		source.ExternalIDs[i].FirstSeen = domain.NormalizeOriginTime(source.ExternalIDs[i].FirstSeen)
	}
	return source
}

// validateRecordSourceRef rejects provenance that is malformed or that names
// another project, so a hand-edited or hostile source field cannot make a
// record look curated.
func validateRecordSourceRef(source *domain.SourceRef, projectID string) error {
	if source == nil {
		return nil
	}
	if err := source.Validate(); err != nil {
		return err
	}
	if source.ProjectID != "" && projectID != "" && source.ProjectID != projectID {
		return domain.NewValidationError("source.projectId", "does not match the record project")
	}
	return nil
}

type handoffFrontmatter struct {
	markdown.Frontmatter  `yaml:",inline"`
	provenanceFrontmatter `yaml:",inline"`
	validityFrontmatter   `yaml:",inline"`
	relationsFrontmatter  `yaml:",inline"`
	mergeFrontmatter      `yaml:",inline"`
	reviewFrontmatter     `yaml:",inline"`
	taxonomyFrontmatter   `yaml:",inline"`
	ID                    string                `yaml:"id,omitempty"`
	Pinned                bool                  `yaml:"pinned,omitempty"`
	Source                *sourceRefFrontmatter `yaml:"source,omitempty"`
	CreatedAt             time.Time             `yaml:"created_at,omitempty"`
}

// AppendNote appends one note section to projects/<id>/notes/YYYY-MM-DD.md.
// Notes with the same UTC date share one file; IDs default to
// note-<date>-<slug> and gain a numeric suffix when already present.
func (s *Store) AppendNote(ctx context.Context, note domain.Note) (domain.SyncRevision, error) {
	if err := contextError(ctx); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := note.Validate(); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := s.requireProject(note.ProjectID); err != nil {
		return domain.SyncRevision{}, err
	}
	dir, err := s.projectDir(note.ProjectID)
	if err != nil {
		return domain.SyncRevision{}, err
	}

	createdAt := note.CreatedAt
	if createdAt.IsZero() {
		createdAt = s.nowUTC()
	} else {
		createdAt = createdAt.UTC()
	}
	date := createdAt.Format("2006-01-02")
	updatedAt := note.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = s.nowUTC()
	} else {
		updatedAt = updatedAt.UTC()
	}
	path := filepath.Join(dir, notesDir, date+".md")

	// The daily file is read, extended and rewritten as one step. The lock keeps
	// a concurrent AppendNote from reading the same old content and dropping
	// this note.
	err = withFileLock(ctx, path, func() error {
		return appendNoteLocked(path, note, date, createdAt, updatedAt)
	})
	if err != nil {
		return domain.SyncRevision{}, err
	}
	return revisionAfterWrite(s, ctx)
}

const (
	// quarantineInfix marks a notes file moved aside because it no longer
	// parses: <date>.md.corrupt-<unix-nanos>.
	quarantineInfix  = ".md.corrupt-"
	quarantineReason = "quarantined: the daily notes file did not parse; repair it and merge it back into <date>.md"
)

// notesFileParses reports whether a daily notes file can be read back.
func notesFileParses(raw []byte) bool {
	var frontmatter noteFileFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return false
	}
	_, err = parseNotesBody(body, time.Time{})
	return err == nil
}

func quarantine(path string, now time.Time) error {
	aside := strings.TrimSuffix(path, ".md") + quarantineInfix + fmt.Sprint(now.UnixNano())
	if err := renameFile(path, aside); err != nil {
		return fmt.Errorf("fsstore: quarantine unparseable notes %s: %w", path, err)
	}
	return nil
}

// appendNoteLocked performs the read-modify-write of one daily notes file. The
// caller must hold the lock for path. A damaged file is quarantined and a fresh
// one starts, so one broken day never blocks today's notes.
func appendNoteLocked(path string, note domain.Note, date string, createdAt, updatedAt time.Time) error {
	raw, err := os.ReadFile(path)
	if err == nil && !notesFileParses(raw) {
		if err := quarantine(path, updatedAt); err != nil {
			return err
		}
		raw, err = nil, os.ErrNotExist
	}
	switch {
	case err == nil:
	case os.IsNotExist(err):
		raw = nil
	default:
		return fmt.Errorf("fsstore: read notes %s: %w", path, err)
	}
	rendered, err := noteFileWithEntryContent(raw, note, date, createdAt, updatedAt)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, rendered); err != nil {
		return fmt.Errorf("fsstore: write notes %s: %w", path, err)
	}
	return nil
}

// noteFileWithEntry returns the content the daily notes file at path would have
// after appending note. It performs the same read and parse steps as
// appendNoteLocked but writes nothing and never quarantines, so a merge can
// build several entries and publish them under one manifest.
func noteFileWithEntry(path string, note domain.Note, date string, createdAt, updatedAt time.Time) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("fsstore: read notes %s: %w", path, err)
		}
		raw = nil
	}
	if raw != nil && !notesFileParses(raw) {
		return nil, fmt.Errorf("fsstore: notes %s do not parse; repair the file before merging into it", path)
	}
	return noteFileWithEntryContent(raw, note, date, createdAt, updatedAt)
}

// noteFileWithEntryContent is noteFileWithEntry over an in-memory content, so a
// caller can append several entries without reading the file again.
func noteFileWithEntryContent(raw []byte, note domain.Note, date string, createdAt, updatedAt time.Time) ([]byte, error) {
	var frontmatter noteFileFrontmatter
	body := ""
	switch {
	case raw != nil:
		parsed, parseErr := markdown.Parse(raw, &frontmatter)
		if parseErr != nil {
			return nil, fmt.Errorf("fsstore: parse notes: %w", parseErr)
		}
		body = parsed
		if err := validateRecordFrontmatter("notes", frontmatter.Frontmatter, "note"); err != nil {
			return nil, err
		}
		if err := checkProjectMatch("notes", frontmatter.ProjectID, note.ProjectID); err != nil {
			return nil, err
		}
	default:
		body = fmt.Sprintf("# Notes — %s\n\n", date)
		frontmatter = noteFileFrontmatter{
			Frontmatter: markdown.Frontmatter{
				ProjectID:        note.ProjectID,
				Kind:             "note",
				UpdatedAt:        updatedAt,
				ContentUpdatedAt: contentTimePtr(updatedAt),
				SchemaVersion:    SchemaVersion,
			},
			Date: date,
		}
	}

	existing, err := parseNotesBody(body, createdAt)
	if err != nil {
		return nil, fmt.Errorf("fsstore: parse notes: %w", err)
	}
	usedIDs := make(map[string]struct{}, len(existing))
	for _, existingNote := range existing {
		usedIDs[existingNote.ID] = struct{}{}
	}
	id := strings.TrimSpace(note.ID)
	if id == "" {
		id = nextNoteID(usedIDs, date, note.Title)
	} else if _, conflict := usedIDs[id]; conflict {
		return nil, fmt.Errorf("fsstore: note %q: %w", id, domain.ErrConflict)
	}

	entry := renderNoteEntry(noteMetadata{
		provenanceFrontmatter: provenanceToFrontmatter(note.Provenance),
		validityFrontmatter:   validityToFrontmatter(note.Validity, createdAt),
		relationsFrontmatter:  relationsToFrontmatter(note.Relations),
		mergeFrontmatter:      mergeToFrontmatter(note.MergeInfo),
		reviewFrontmatter:     reviewToFrontmatter(note.ReviewSchedule),
		taxonomyFrontmatter:   taxonomyToFrontmatter(note.Taxonomy),
		ID:                    id,
		Title:                 note.Title,
		Tags:                  nonNilStrings(note.Tags),
		Pinned:                note.Pinned,
		Permalink:             note.Permalink,
		Source:                note.Source,
		CreatedAt:             createdAt,
	}, appendHistory(note.Body, note.History))
	if body != "" && !strings.HasSuffix(body, "\n\n") {
		body = strings.TrimRight(body, "\n") + "\n\n"
	}
	body += entry

	frontmatter.ProjectID = note.ProjectID
	frontmatter.Kind = "note"
	frontmatter.UpdatedAt = updatedAt
	frontmatter.ContentUpdatedAt = contentTimePtr(updatedAt)
	frontmatter.SchemaVersion = SchemaVersion
	frontmatter.Date = date
	rendered, err := markdown.Render(frontmatter, body)
	if err != nil {
		return nil, fmt.Errorf("fsstore: render notes: %w", err)
	}
	return rendered, nil
}

// AppendDecision writes projects/<id>/decisions/YYYY-MM-DD-<slug>.md.
func (s *Store) AppendDecision(ctx context.Context, decision domain.Decision) (domain.SyncRevision, error) {
	if err := contextError(ctx); err != nil {
		return domain.SyncRevision{}, err
	}
	if decision.Status == "" {
		decision.Status = domain.DecisionProposed
	}
	if err := decision.Validate(); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := s.requireProject(decision.ProjectID); err != nil {
		return domain.SyncRevision{}, err
	}
	dir, err := s.projectDir(decision.ProjectID)
	if err != nil {
		return domain.SyncRevision{}, err
	}
	createdAt := recordCreatedAt(decision.CreatedAt, s.nowUTC())
	updatedAt := decision.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = s.nowUTC()
	} else {
		updatedAt = updatedAt.UTC()
	}

	_, err = publishRecord(
		filepath.Join(dir, decisionsDir),
		"decision",
		decision.ID,
		createdAt.Format("2006-01-02")+"-"+slugify(decision.Title),
		func(stem string) ([]byte, error) {
			id := strings.TrimSpace(decision.ID)
			if id == "" {
				id = "decision-" + stem
			}
			frontmatter := decisionFrontmatter{
				Frontmatter: markdown.Frontmatter{
					ProjectID:        decision.ProjectID,
					Kind:             "decision",
					UpdatedAt:        updatedAt,
					ContentUpdatedAt: contentTimePtr(updatedAt),
					SchemaVersion:    SchemaVersion,
					Permalink:        decision.Permalink,
				},
				provenanceFrontmatter: provenanceToFrontmatter(decision.Provenance),
				validityFrontmatter:   validityToFrontmatter(decision.Validity, createdAt),
				relationsFrontmatter:  relationsToFrontmatter(decision.Relations),
				mergeFrontmatter:      mergeToFrontmatter(decision.MergeInfo),
				reviewFrontmatter:     reviewToFrontmatter(decision.ReviewSchedule),
				taxonomyFrontmatter:   taxonomyToFrontmatter(decision.Taxonomy),
				ID:                    id,
				Title:                 decision.Title,
				Status:                decision.Status,
				Pinned:                decision.Pinned,
				Source:                sourceRefToFrontmatter(decision.Source),
				CreatedAt:             createdAt,
			}
			raw, err := markdown.Render(frontmatter, renderDecisionBody(decision))
			if err != nil {
				return nil, fmt.Errorf("fsstore: render decision %q: %w", id, err)
			}
			return raw, nil
		},
	)
	if err != nil {
		return domain.SyncRevision{}, fmt.Errorf("fsstore: write decision %q: %w", decision.Title, err)
	}
	return revisionAfterWrite(s, ctx)
}

// AppendAttempt writes projects/<id>/attempts/YYYY-MM-DD-<slug>.md.
func (s *Store) AppendAttempt(ctx context.Context, attempt domain.Attempt) (domain.SyncRevision, error) {
	if err := contextError(ctx); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := attempt.Validate(); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := s.requireProject(attempt.ProjectID); err != nil {
		return domain.SyncRevision{}, err
	}
	dir, err := s.projectDir(attempt.ProjectID)
	if err != nil {
		return domain.SyncRevision{}, err
	}
	createdAt := recordCreatedAt(attempt.CreatedAt, s.nowUTC())
	updatedAt := attempt.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = s.nowUTC()
	} else {
		updatedAt = updatedAt.UTC()
	}

	_, err = publishRecord(
		filepath.Join(dir, attemptsDir),
		"attempt",
		attempt.ID,
		createdAt.Format("2006-01-02")+"-"+slugify(attempt.Title),
		func(stem string) ([]byte, error) {
			id := strings.TrimSpace(attempt.ID)
			if id == "" {
				id = "attempt-" + stem
			}
			frontmatter := attemptFrontmatter{
				Frontmatter: markdown.Frontmatter{
					ProjectID:        attempt.ProjectID,
					Kind:             "attempt",
					UpdatedAt:        updatedAt,
					ContentUpdatedAt: contentTimePtr(updatedAt),
					SchemaVersion:    SchemaVersion,
					Permalink:        attempt.Permalink,
				},
				provenanceFrontmatter: provenanceToFrontmatter(attempt.Provenance),
				validityFrontmatter:   validityToFrontmatter(attempt.Validity, createdAt),
				relationsFrontmatter:  relationsToFrontmatter(attempt.Relations),
				mergeFrontmatter:      mergeToFrontmatter(attempt.MergeInfo),
				reviewFrontmatter:     reviewToFrontmatter(attempt.ReviewSchedule),
				taxonomyFrontmatter:   taxonomyToFrontmatter(attempt.Taxonomy),
				ID:                    id,
				Title:                 attempt.Title,
				Pinned:                attempt.Pinned,
				Source:                sourceRefToFrontmatter(attempt.Source),
				CreatedAt:             createdAt,
			}
			raw, err := markdown.Render(frontmatter, renderAttemptBody(attempt))
			if err != nil {
				return nil, fmt.Errorf("fsstore: render attempt %q: %w", id, err)
			}
			return raw, nil
		},
	)
	if err != nil {
		return domain.SyncRevision{}, fmt.Errorf("fsstore: write attempt %q: %w", attempt.Title, err)
	}
	return revisionAfterWrite(s, ctx)
}

// AppendHandoff writes projects/<id>/handoffs/YYYY-MM-DD-HHMMSS.md.
func (s *Store) AppendHandoff(ctx context.Context, handoff domain.Handoff) (domain.SyncRevision, error) {
	if err := contextError(ctx); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := handoff.Validate(); err != nil {
		return domain.SyncRevision{}, err
	}
	if err := s.requireProject(handoff.ProjectID); err != nil {
		return domain.SyncRevision{}, err
	}
	dir, err := s.projectDir(handoff.ProjectID)
	if err != nil {
		return domain.SyncRevision{}, err
	}
	createdAt := recordCreatedAt(handoff.CreatedAt, s.nowUTC())

	_, err = publishRecord(
		filepath.Join(dir, handoffsDir),
		"handoff",
		handoff.ID,
		createdAt.Format("2006-01-02-150405"),
		func(stem string) ([]byte, error) {
			id := strings.TrimSpace(handoff.ID)
			if id == "" {
				id = "handoff-" + stem
			}
			handoffUpdatedAt := handoff.UpdatedAt
			if handoffUpdatedAt.IsZero() {
				handoffUpdatedAt = createdAt
			} else {
				handoffUpdatedAt = handoffUpdatedAt.UTC()
			}
			frontmatter := handoffFrontmatter{
				Frontmatter: markdown.Frontmatter{
					ProjectID:        handoff.ProjectID,
					Kind:             "handoff",
					UpdatedAt:        handoffUpdatedAt,
					ContentUpdatedAt: contentTimePtr(handoffUpdatedAt),
					SchemaVersion:    SchemaVersion,
					Permalink:        handoff.Permalink,
				},
				provenanceFrontmatter: provenanceToFrontmatter(handoff.Provenance),
				validityFrontmatter:   validityToFrontmatter(handoff.Validity, createdAt),
				relationsFrontmatter:  relationsToFrontmatter(handoff.Relations),
				mergeFrontmatter:      mergeToFrontmatter(handoff.MergeInfo),
				reviewFrontmatter:     reviewToFrontmatter(handoff.ReviewSchedule),
				taxonomyFrontmatter:   taxonomyToFrontmatter(handoff.Taxonomy),
				ID:                    id,
				Pinned:                handoff.Pinned,
				Source:                sourceRefToFrontmatter(handoff.Source),
				CreatedAt:             createdAt,
			}
			raw, err := markdown.Render(frontmatter, renderHandoffBody(handoff))
			if err != nil {
				return nil, fmt.Errorf("fsstore: render handoff %q: %w", id, err)
			}
			return raw, nil
		},
	)
	if err != nil {
		return domain.SyncRevision{}, fmt.Errorf("fsstore: write handoff: %w", err)
	}
	return revisionAfterWrite(s, ctx)
}

func recordCreatedAt(value time.Time, fallback time.Time) time.Time {
	if value.IsZero() {
		return fallback
	}
	return value.UTC()
}

// publishRecord writes one create-only record file. A globally unique id
// (<kind>-<date>-<slug>-<ULID>) is used as the file name and a taken name is
// reported as ErrTargetExists, never as a "-2" file with the same id. An empty
// or legacy id keeps the human-readable <legacyBase>.md name and the numeric
// suffix rule of older engines, so old callers and old data stay readable.
func publishRecord(dir, kind, id, legacyBase string, render func(stem string) ([]byte, error)) (string, error) {
	if recordID := strings.TrimSpace(id); domain.IsRecordID(kind, recordID) {
		err := publishRecordFileExact(dir, kind, recordID, func() ([]byte, error) {
			return render(recordID)
		})
		if err != nil {
			return "", err
		}
		return recordID, nil
	}
	return publishRecordFile(dir, legacyBase, render)
}

func nextNoteID(used map[string]struct{}, date, title string) string {
	base := "note-" + date + "-" + slugify(title)
	if _, exists := used[base]; !exists {
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", base, suffix)
		if _, exists := used[candidate]; !exists {
			return candidate
		}
	}
}

func renderNoteEntry(metadata noteMetadata, body string) string {
	rawMetadata, err := json.Marshal(metadata)
	if err != nil {
		rawMetadata = []byte(`{"id":"note"}`)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s%s%s\n", noteMarkerPrefix, rawMetadata, noteMarkerSuffix)
	title := singleLine(metadata.Title)
	if title == "" {
		title = "Note"
	}
	fmt.Fprintf(&out, "## %s\n\n", title)
	out.WriteString(strings.TrimRight(body, "\n"))
	out.WriteString("\n\n")
	return out.String()
}

func renderDecisionBody(decision domain.Decision) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# %s\n\n", singleLine(decision.Title))
	fmt.Fprintf(&out, "Status: %s\n\n", decision.Status)
	out.WriteString("## Context\n\n")
	out.WriteString(strings.TrimSpace(decision.Context))
	out.WriteString("\n\n## Alternatives\n\n")
	writeRecordList(&out, decision.Alternatives)
	out.WriteString("\n## Consequences\n\n")
	writeRecordList(&out, decision.Consequences)
	out.WriteString("\n## Evidence\n\n")
	writeRecordList(&out, decision.Evidence)
	out.WriteString("\n## Paths\n\n")
	writeRecordList(&out, decision.Paths)
	if section := renderHistorySection(decision.History); section != "" {
		out.WriteString("\n")
		out.WriteString(section)
	}
	return out.String()
}

func renderAttemptBody(attempt domain.Attempt) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# %s\n\n", singleLine(attempt.Title))
	out.WriteString("## Hypothesis\n\n")
	out.WriteString(strings.TrimSpace(attempt.Hypothesis))
	out.WriteString("\n\n## Result\n\n")
	out.WriteString(strings.TrimSpace(attempt.Result))
	out.WriteString("\n\n## Why it failed\n\n")
	out.WriteString(strings.TrimSpace(attempt.Reason))
	if section := renderHistorySection(attempt.History); section != "" {
		out.WriteString("\n\n")
		out.WriteString(section)
	}
	return out.String()
}

func renderHandoffBody(handoff domain.Handoff) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# Handoff — %s\n\n", handoff.CreatedAt.UTC().Format(time.RFC3339))
	out.WriteString("## Summary\n\n")
	out.WriteString(strings.TrimSpace(handoff.Summary))
	out.WriteString("\n\n## Git context\n\n")
	out.WriteString(strings.TrimSpace(handoff.GitContext))
	out.WriteString("\n\n## Next action\n\n")
	out.WriteString(strings.TrimSpace(handoff.NextAction))
	if section := renderHistorySection(handoff.History); section != "" {
		out.WriteString("\n\n")
		out.WriteString(section)
	}
	return out.String()
}

func writeRecordList(out *strings.Builder, items []string) {
	if len(items) == 0 {
		out.WriteString("_None recorded._\n")
		return
	}
	for _, item := range items {
		writeListItem(out, item)
	}
}
