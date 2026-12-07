package eval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// TaskFileVersion is the only question-set schema RunCorpus understands.
const TaskFileVersion = 1

// TaskFile is a question set for an existing data directory. It is backward
// compatible with eval/realqueries.json: every addition is optional.
type TaskFile struct {
	Version int          `json:"version"`
	Source  string       `json:"source,omitempty"`
	Queries []CorpusTask `json:"queries"`

	// Digest is a SHA-256 over the LF-normalized file bytes, filled by
	// LoadTasks. A baseline of a corpus run records it as fixture_digest.
	Digest string `json:"-"`
}

// CorpusTask is one labelled question against a real corpus.
type CorpusTask struct {
	// ID names the task in reports; empty becomes task-<1-based index>.
	ID      string `json:"id,omitempty"`
	Project string `json:"project"`
	Query   string `json:"query"`
	// ExpectedID and ExpectedIDs merge into the expected set.
	ExpectedID   string   `json:"expected_id,omitempty"`
	ExpectedIDs  []string `json:"expected_ids,omitempty"`
	ForbiddenIDs []string `json:"forbidden_ids,omitempty"`
	Category     string   `json:"category,omitempty"`
	// ReferenceHit says whether the old tool answered this question; it feeds
	// the parity verdict (spec S8 stage M3). Nil means not measured.
	ReferenceHit *bool  `json:"reference_hit,omitempty"`
	Note         string `json:"note,omitempty"`
}

// TaskName returns the task id, or task-<index> for an unnamed task.
func (t CorpusTask) TaskName(index int) string {
	if id := strings.TrimSpace(t.ID); id != "" {
		return id
	}
	return fmt.Sprintf("task-%d", index+1)
}

// Expected returns expected_id and expected_ids merged, trimmed and without
// duplicates, in file order.
func (t CorpusTask) Expected() []string {
	return uniqueTrimmed(append([]string{t.ExpectedID}, t.ExpectedIDs...))
}

// Forbidden returns forbidden_ids trimmed and without duplicates.
func (t CorpusTask) Forbidden() []string {
	return uniqueTrimmed(t.ForbiddenIDs)
}

// LoadTasks reads and validates a question set. Unknown JSON keys are
// rejected, so a typo cannot silently drop a label.
func LoadTasks(path string) (TaskFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return TaskFile{}, fmt.Errorf("eval: read tasks: %w", err)
	}
	return ParseTasks(raw)
}

// ParseTasks decodes and validates one JSON question set.
func ParseTasks(raw []byte) (TaskFile, error) {
	// Editors on Windows may save JSON with a UTF-8 byte-order mark, which
	// the JSON decoder refuses.
	raw = bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF"))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var file TaskFile
	if err := decoder.Decode(&file); err != nil {
		return TaskFile{}, fmt.Errorf("eval: decode tasks: %w", err)
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return TaskFile{}, errors.New("eval: tasks: the file must contain exactly one JSON document")
	}
	if err := file.Validate(); err != nil {
		return TaskFile{}, err
	}
	sum := sha256.Sum256(normalizeLineEndings(raw))
	file.Digest = hex.EncodeToString(sum[:])
	return file, nil
}

// Validate checks the schema rules that do not need the corpus.
func (f TaskFile) Validate() error {
	if f.Version != TaskFileVersion {
		return fmt.Errorf("eval: tasks: version = %d, want %d", f.Version, TaskFileVersion)
	}
	if len(f.Queries) == 0 {
		return errors.New("eval: tasks: no queries")
	}
	seen := make(map[string]int, len(f.Queries))
	for index, task := range f.Queries {
		name := task.TaskName(index)
		if previous, duplicate := seen[name]; duplicate {
			return fmt.Errorf("eval: tasks: query %d repeats the id %q of query %d", index+1, name, previous+1)
		}
		seen[name] = index
		if err := task.validate(); err != nil {
			return fmt.Errorf("eval: tasks: query %d (%s): %w", index+1, name, err)
		}
	}
	return nil
}

func (t CorpusTask) validate() error {
	if strings.TrimSpace(t.Project) == "" {
		return errors.New("project is required")
	}
	if strings.TrimSpace(t.Query) == "" {
		return errors.New("query is required")
	}
	expected := t.Expected()
	if len(expected) == 0 {
		return errors.New("expected_id or expected_ids needs at least one record id")
	}
	for _, id := range t.Forbidden() {
		if contains(expected, id) {
			return fmt.Errorf("id %q is both expected and forbidden", id)
		}
	}
	return nil
}

// task converts the question to the shared task shape of the runner.
func (t CorpusTask) task(index int) Task {
	return Task{
		ID: t.TaskName(index), Query: strings.TrimSpace(t.Query), Category: strings.TrimSpace(t.Category),
		Expected: t.Expected(), Forbidden: t.Forbidden(),
	}
}

func uniqueTrimmed(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" && !contains(out, trimmed) {
			out = append(out, trimmed)
		}
	}
	return out
}
