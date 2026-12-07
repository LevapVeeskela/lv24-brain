package fsstore

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
)

type stateBody struct {
	goal          string
	active        []string
	blocked       []string
	nextAction    string
	openQuestions []string
}

func parseStateBody(body string) stateBody {
	sections := splitSections(body, "goal", "active", "blocked", "next action", "open questions")
	return stateBody{
		goal:          strings.TrimSpace(sections["goal"]),
		active:        parseListSection(sections["active"]),
		blocked:       parseListSection(sections["blocked"]),
		nextAction:    strings.TrimSpace(sections["next action"]),
		openQuestions: parseListSection(sections["open questions"]),
	}
}

// splitSections maps lowercased level-two headings to their trimmed content.
// Only known headings start a new section, so free text may contain its own
// level-two headings without being truncated.
func splitSections(body string, known ...string) map[string]string {
	knownHeadings := make(map[string]struct{}, len(known))
	for _, name := range known {
		knownHeadings[strings.ToLower(name)] = struct{}{}
	}
	sections := make(map[string]string)
	current := ""
	content := make([]string, 0, 8)
	flush := func() {
		if current != "" {
			sections[current] = strings.TrimSpace(strings.Join(content, "\n"))
		}
	}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			heading := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")))
			if _, ok := knownHeadings[heading]; ok {
				flush()
				current = heading
				content = content[:0]
				continue
			}
		}
		if current != "" {
			content = append(content, line)
		}
	}
	flush()
	return sections
}

// parseListSection parses Markdown bullet items. Indented continuation lines are
// folded back into the item with newlines, matching writeListItem.
func parseListSection(section string) []string {
	items := make([]string, 0)
	current := make([]string, 0, 1)
	flush := func() {
		if len(current) > 0 {
			items = append(items, strings.TrimSpace(strings.Join(current, "\n")))
			current = current[:0]
		}
	}
	for _, line := range strings.Split(section, "\n") {
		switch {
		case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* "):
			flush()
			current = append(current, strings.TrimRight(line[2:], " \t"))
		case len(current) > 0 && (strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")):
			continuation := strings.TrimPrefix(line, "  ")
			continuation = strings.TrimPrefix(continuation, "\t")
			current = append(current, strings.TrimRight(continuation, " \t"))
		default:
			if strings.TrimSpace(line) == "" {
				flush()
				continue
			}
			flush()
		}
	}
	flush()
	return items
}

func firstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(trimmed[2:])
		}
	}
	return ""
}

func bodyPreamble(body string, known ...string) string {
	knownHeadings := make(map[string]struct{}, len(known))
	for _, name := range known {
		knownHeadings[strings.ToLower(name)] = struct{}{}
	}
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "## ") {
			continue
		}
		heading := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")))
		if _, ok := knownHeadings[heading]; ok {
			return strings.Join(lines[:i], "\n")
		}
	}
	return body
}

func parseStatusLine(preamble string) domain.DecisionStatus {
	for _, line := range strings.Split(preamble, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), "status") {
			return domain.DecisionStatus(strings.TrimSpace(value))
		}
	}
	return ""
}

// decisionSections are the known "## " headings of a decision body.
var decisionSections = []string{"context", "alternatives", "consequences", "evidence", "paths"}

func parseDecisionBody(body string) (string, domain.DecisionStatus, string, []string, []string, []string, []string) {
	sections := splitSections(body, decisionSections...)
	return firstHeading(body),
		parseStatusLine(bodyPreamble(body, decisionSections...)),
		strings.TrimSpace(sections["context"]),
		parseListSection(sections["alternatives"]),
		parseListSection(sections["consequences"]),
		parseListSection(sections["evidence"]),
		parseListSection(sections["paths"])
}

func parseAttemptBody(body string) (string, string, string, string) {
	sections := splitSections(body, "hypothesis", "result", "why it failed")
	return firstHeading(body),
		strings.TrimSpace(sections["hypothesis"]),
		strings.TrimSpace(sections["result"]),
		strings.TrimSpace(sections["why it failed"])
}

// legacyHandoffHeadings are the sections of handoffs migrated from the legacy
// tool. They bound the engine sections, so an empty "## Next action" never
// swallows the following heading, and fill summary and git context when the
// engine sections are absent.
var legacyHandoffHeadings = []string{"objective", "completed", "unfinished", "blockers", "evidence", "git log"}

func parseHandoffBody(body string) (string, string, string) {
	sections := splitSections(body, append([]string{"summary", "git context", "next action"}, legacyHandoffHeadings...)...)
	summary := strings.TrimSpace(sections["summary"])
	if summary == "" {
		summary = strings.TrimSpace(sections["objective"])
	}
	gitContext := strings.TrimSpace(sections["git context"])
	if gitContext == "" {
		gitContext = strings.TrimSpace(sections["git log"])
	}
	return summary, gitContext, strings.TrimSpace(sections["next action"])
}

func parseNoteMarker(line string) (noteMetadata, bool, error) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, noteMarkerPrefix) || !strings.HasSuffix(trimmed, noteMarkerSuffix) {
		return noteMetadata{}, false, nil
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(trimmed, noteMarkerPrefix), noteMarkerSuffix)
	var metadata noteMetadata
	if err := json.Unmarshal([]byte(payload), &metadata); err != nil {
		return noteMetadata{}, false, fmt.Errorf("invalid note metadata: %w", err)
	}
	return metadata, true, nil
}

// parseNotesBody reads marker-delimited entries written by AppendNote and also
// accepts hand-written level-two sections as notes. Hand-written notes get a
// deterministic fallback ID based on the file date.
func parseNotesBody(body string, defaultDate time.Time) ([]domain.Note, error) {
	lines := strings.Split(body, "\n")
	date := ""
	if !defaultDate.IsZero() {
		date = defaultDate.UTC().Format("2006-01-02")
	}
	used := make(map[string]struct{})
	notes := make([]domain.Note, 0)
	i := 0
	for i < len(lines) {
		metadata, isMarker, err := parseNoteMarker(lines[i])
		if err != nil {
			return nil, err
		}
		if isMarker {
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
			title := metadata.Title
			if i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "## ") {
				title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), "## "))
				i++
			}
			if i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
			start := i
			for i < len(lines) {
				if _, next, markerErr := parseNoteMarker(lines[i]); markerErr == nil && next {
					break
				}
				i++
			}
			id := metadata.ID
			if id == "" {
				id = nextNoteID(used, date, title)
			}
			used[id] = struct{}{}
			validity, err := validityFromFrontmatter(metadata.validityFrontmatter, metadata.CreatedAt.UTC())
			if err != nil {
				return nil, err
			}
			relations, err := relationsFromFrontmatter(metadata.relationsFrontmatter, "note.relations", id)
			if err != nil {
				return nil, err
			}
			merge, err := mergeFromFrontmatter(metadata.mergeFrontmatter, "note.merge", id)
			if err != nil {
				return nil, err
			}
			review, err := reviewFromFrontmatter(metadata.reviewFrontmatter)
			if err != nil {
				return nil, err
			}
			taxonomy, err := taxonomyFromFrontmatter(metadata.taxonomyFrontmatter)
			if err != nil {
				return nil, err
			}
			currentBody, history := splitHistorySection(strings.Join(lines[start:i], "\n"))
			notes = append(notes, domain.Note{
				ID:             id,
				Title:          title,
				Body:           strings.TrimRight(currentBody, "\n"),
				Tags:           nonNilStrings(metadata.Tags),
				Pinned:         metadata.Pinned,
				Permalink:      metadata.Permalink,
				Source:         normalizeSourceOrigins(metadata.Source),
				Provenance:     provenanceFromFrontmatter(metadata.provenanceFrontmatter),
				Validity:       validity,
				MergeInfo:      merge,
				Taxonomy:       taxonomy,
				TopicHistory:   domain.TopicHistory{History: history},
				Relations:      relations,
				ReviewSchedule: review,
				CreatedAt:      metadata.CreatedAt.UTC(),
			})
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "## ") {
			title := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), "## "))
			i++
			if i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
			start := i
			for i < len(lines) {
				trimmed := strings.TrimSpace(lines[i])
				if strings.HasPrefix(trimmed, "## ") {
					break
				}
				if _, marker, markerErr := parseNoteMarker(lines[i]); markerErr == nil && marker {
					break
				}
				i++
			}
			id := nextNoteID(used, date, title)
			used[id] = struct{}{}
			createdAt := time.Time{}
			if !defaultDate.IsZero() {
				createdAt = time.Date(defaultDate.Year(), defaultDate.Month(), defaultDate.Day(), 0, 0, 0, 0, time.UTC)
			}
			notes = append(notes, domain.Note{
				ID:    id,
				Title: title,
				Body:  strings.TrimRight(strings.Join(lines[start:i], "\n"), "\n"),
				// A hand-written section has no provenance marker: it is the
				// owner's own text, reviewed by definition.
				Provenance: domain.Provenance{Reviewed: true},
				Validity:   domain.Validity{ValidFrom: createdAt},
				CreatedAt:  createdAt,
			})
			continue
		}
		i++
	}
	return notes, nil
}

func readNotesFile(path string) (noteFileFrontmatter, []domain.Note, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return noteFileFrontmatter{}, nil, err
	}
	var frontmatter noteFileFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return noteFileFrontmatter{}, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRecordFrontmatter(path, frontmatter.Frontmatter, "note"); err != nil {
		return noteFileFrontmatter{}, nil, err
	}
	notes, err := parseNotesBody(body, frontmatter.UpdatedAt)
	if err != nil {
		return noteFileFrontmatter{}, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	for i := range notes {
		notes[i].ProjectID = frontmatter.ProjectID
		notes[i].UpdatedAt = frontmatter.UpdatedAt.UTC()
		notes[i].ContentUpdatedAt = contentUpdatedAt(frontmatter.Frontmatter)
		if err := validateRecordSourceRef(notes[i].Source, frontmatter.ProjectID); err != nil {
			// Invalid provenance must not yield a valid curated record; the
			// whole daily file is reported as a problem so it can be fixed.
			return noteFileFrontmatter{}, nil, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	return frontmatter, notes, nil
}

// contentUpdatedAt resolves the last text change of a parsed record. Files
// written before content_updated_at existed fall back to updated_at, which is
// the conservative answer: an old record is not hidden from a --since window.
func contentUpdatedAt(frontmatter markdown.Frontmatter) time.Time {
	if frontmatter.ContentUpdatedAt != nil {
		return frontmatter.ContentUpdatedAt.UTC()
	}
	if !frontmatter.UpdatedAt.IsZero() {
		return frontmatter.UpdatedAt.UTC()
	}
	return time.Time{}
}

// contentTimePtr renders a content edit time into frontmatter. A zero time is
// omitted, so a metadata-only rewrite of a legacy file does not invent one.
func contentTimePtr(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	utc := at.UTC()
	return &utc
}

func readDecisionFile(path string) (domain.Decision, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.Decision{}, err
	}
	var frontmatter decisionFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRecordFrontmatter(path, frontmatter.Frontmatter, "decision"); err != nil {
		return domain.Decision{}, err
	}
	currentBody, history := splitHistorySection(body)
	title, status, contextText, alternatives, consequences, evidence, paths := parseDecisionBody(currentBody)
	if title == "" {
		title = frontmatter.Title
	}
	if status == "" {
		status = frontmatter.Status
	}
	if status == "" {
		status = domain.DecisionProposed
	}
	source, err := sourceRefFromFrontmatter(frontmatter.Source)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRecordSourceRef(source, frontmatter.ProjectID); err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	validity, err := validityFromFrontmatter(frontmatter.validityFrontmatter, frontmatter.CreatedAt.UTC())
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	relations, err := relationsFromFrontmatter(frontmatter.relationsFrontmatter, "decision.relations", frontmatter.ID)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	merge, err := mergeFromFrontmatter(frontmatter.mergeFrontmatter, "decision.merge", frontmatter.ID)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	review, err := reviewFromFrontmatter(frontmatter.reviewFrontmatter)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	taxonomy, err := taxonomyFromFrontmatter(frontmatter.taxonomyFrontmatter)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return domain.Decision{
		ID:               frontmatter.ID,
		ProjectID:        frontmatter.ProjectID,
		Title:            title,
		Status:           status,
		Pinned:           frontmatter.Pinned,
		Context:          contextText,
		Alternatives:     alternatives,
		Consequences:     consequences,
		Evidence:         evidence,
		Paths:            paths,
		Permalink:        frontmatter.Permalink,
		Source:           source,
		Provenance:       provenanceFromFrontmatter(frontmatter.provenanceFrontmatter),
		Validity:         validity,
		MergeInfo:        merge,
		Taxonomy:         taxonomy,
		TopicHistory:     domain.TopicHistory{History: history},
		Relations:        relations,
		ReviewSchedule:   review,
		CreatedAt:        frontmatter.CreatedAt.UTC(),
		UpdatedAt:        frontmatter.UpdatedAt.UTC(),
		ContentUpdatedAt: contentUpdatedAt(frontmatter.Frontmatter),
	}, nil
}

func readAttemptFile(path string) (domain.Attempt, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.Attempt{}, err
	}
	var frontmatter attemptFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRecordFrontmatter(path, frontmatter.Frontmatter, "attempt"); err != nil {
		return domain.Attempt{}, err
	}
	currentBody, history := splitHistorySection(body)
	title, hypothesis, result, reason := parseAttemptBody(currentBody)
	if title == "" {
		title = frontmatter.Title
	}
	source, err := sourceRefFromFrontmatter(frontmatter.Source)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRecordSourceRef(source, frontmatter.ProjectID); err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	validity, err := validityFromFrontmatter(frontmatter.validityFrontmatter, frontmatter.CreatedAt.UTC())
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	relations, err := relationsFromFrontmatter(frontmatter.relationsFrontmatter, "attempt.relations", frontmatter.ID)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	merge, err := mergeFromFrontmatter(frontmatter.mergeFrontmatter, "attempt.merge", frontmatter.ID)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	review, err := reviewFromFrontmatter(frontmatter.reviewFrontmatter)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	taxonomy, err := taxonomyFromFrontmatter(frontmatter.taxonomyFrontmatter)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return domain.Attempt{
		ID:               frontmatter.ID,
		ProjectID:        frontmatter.ProjectID,
		Title:            title,
		Pinned:           frontmatter.Pinned,
		Hypothesis:       hypothesis,
		Result:           result,
		Reason:           reason,
		Permalink:        frontmatter.Permalink,
		Source:           source,
		Provenance:       provenanceFromFrontmatter(frontmatter.provenanceFrontmatter),
		Validity:         validity,
		MergeInfo:        merge,
		Taxonomy:         taxonomy,
		TopicHistory:     domain.TopicHistory{History: history},
		Relations:        relations,
		ReviewSchedule:   review,
		CreatedAt:        frontmatter.CreatedAt.UTC(),
		UpdatedAt:        frontmatter.UpdatedAt.UTC(),
		ContentUpdatedAt: contentUpdatedAt(frontmatter.Frontmatter),
	}, nil
}

func readHandoffFile(path string) (domain.Handoff, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.Handoff{}, err
	}
	var frontmatter handoffFrontmatter
	body, err := markdown.Parse(raw, &frontmatter)
	if err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRecordFrontmatter(path, frontmatter.Frontmatter, "handoff"); err != nil {
		return domain.Handoff{}, err
	}
	currentBody, history := splitHistorySection(body)
	summary, gitContext, nextAction := parseHandoffBody(currentBody)
	source, err := sourceRefFromFrontmatter(frontmatter.Source)
	if err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRecordSourceRef(source, frontmatter.ProjectID); err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	validity, err := validityFromFrontmatter(frontmatter.validityFrontmatter, frontmatter.CreatedAt.UTC())
	if err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	relations, err := relationsFromFrontmatter(frontmatter.relationsFrontmatter, "handoff.relations", frontmatter.ID)
	if err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	merge, err := mergeFromFrontmatter(frontmatter.mergeFrontmatter, "handoff.merge", frontmatter.ID)
	if err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	review, err := reviewFromFrontmatter(frontmatter.reviewFrontmatter)
	if err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	taxonomy, err := taxonomyFromFrontmatter(frontmatter.taxonomyFrontmatter)
	if err != nil {
		return domain.Handoff{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return domain.Handoff{
		ID:               frontmatter.ID,
		ProjectID:        frontmatter.ProjectID,
		Summary:          summary,
		Pinned:           frontmatter.Pinned,
		GitContext:       gitContext,
		NextAction:       nextAction,
		Permalink:        frontmatter.Permalink,
		Source:           source,
		Provenance:       provenanceFromFrontmatter(frontmatter.provenanceFrontmatter),
		Validity:         validity,
		MergeInfo:        merge,
		Taxonomy:         taxonomy,
		TopicHistory:     domain.TopicHistory{History: history},
		Relations:        relations,
		ReviewSchedule:   review,
		CreatedAt:        frontmatter.CreatedAt.UTC(),
		UpdatedAt:        frontmatter.UpdatedAt.UTC(),
		ContentUpdatedAt: contentUpdatedAt(frontmatter.Frontmatter),
	}, nil
}
