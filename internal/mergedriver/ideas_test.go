package mergedriver_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/mergedriver"
)

const (
	ideaID   = "idea-2026-12-10-demo-01jcs6abcdefghjkmnpqrstvwx"
	ideaPath = "projects/demo/ideas/" + ideaID + ".md"
)

// ideaOptions validates with the store's reader, like the CLI driver.
func ideaOptions() mergedriver.Options {
	return mergedriver.Options{Path: ideaPath, ValidateIdea: fsstore.ValidateIdeaFile}
}

// ideaFixture renders a synthetic idea file. extra is appended to the front
// matter verbatim (indented blocks included).
func ideaFixture(updatedAt, status, extra, body string) []byte {
	text := "---\n" +
		"project_id: demo\n" +
		"kind: idea\n" +
		"updated_at: " + updatedAt + "\n" +
		"schema_version: 1\n" +
		"id: " + ideaID + "\n" +
		"title: Demo\n" +
		"status: " + status + "\n" +
		"priority: normal\n" +
		extra +
		"created_at: 2026-12-10T08:00:00Z\n" +
		"---\n"
	if body != "" {
		text += "\n" + body + "\n"
	}
	return []byte(text)
}

func claimBlock(session, at string) string {
	return "claim:\n    session: " + session + "\n    harness: claude\n    machine: host-" + session + "\n    at: \"" + at + "\"\n    from: open\n"
}

func doneBlock(at string) string {
	return "completed_at: \"" + at + "\"\ncompletion:\n    by: owner\n    confirmed: true\n"
}

func deferredBlock(seen int, at string) string {
	return fmt.Sprintf("deferred:\n    session: s0\n    why: later\n    seen: %d\n    last_seen_at: \"%s\"\n", seen, at)
}

func mustMerge(t *testing.T, base, ours, theirs []byte) mergedriver.Result {
	t.Helper()
	result, err := mergedriver.MergeIdeas(base, ours, theirs, ideaOptions())
	if err != nil {
		t.Fatalf("MergeIdeas: %v", err)
	}
	if err := fsstore.ValidateIdeaFile(result.Merged, ideaPath); err != nil {
		t.Fatalf("merged idea does not read back: %v\n%s", err, result.Merged)
	}
	return result
}

func TestMergeIdeasKeepsBacklogKeysFromOneSide(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "Body")
	ours := ideaFixture("2026-12-10T09:00:00Z", "open", "", "Body edited")
	theirs := ideaFixture("2026-12-10T10:00:00Z", "doing", claimBlock("s1", "2026-12-10T10:00:00Z")+
		deferredBlock(1, "2026-12-10T08:00:00Z"), "Body")
	result := mustMerge(t, base, ours, theirs)
	merged := string(result.Merged)
	for _, want := range []string{"claim:", "session: s1", "deferred:", "why: later", "status: doing", "Body edited", "2026-12-10T10:00:00Z"} {
		if !strings.Contains(merged, want) {
			t.Fatalf("merged idea lacks %q:\n%s", want, merged)
		}
	}
	if len(result.Conflicts) != 0 {
		t.Fatalf("one-sided changes are not conflicts: %+v", result.Conflicts)
	}
}

// Acceptance item 7 (second half): two machines started the same idea; the
// newer claim survives whichever side git calls ours.
func TestMergeIdeasTwoClaimsKeepNewer(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "")
	older := ideaFixture("2026-12-10T09:00:00Z", "doing", claimBlock("s-old", "2026-12-10T09:00:00Z"), "")
	newer := ideaFixture("2026-12-10T09:30:00Z", "doing", claimBlock("s-new", "2026-12-10T09:30:00Z"), "")
	for _, order := range [][2][]byte{{older, newer}, {newer, older}} {
		result := mustMerge(t, base, order[0], order[1])
		merged := string(result.Merged)
		if !strings.Contains(merged, "session: s-new") || strings.Contains(merged, "s-old") {
			t.Fatalf("newer claim not kept:\n%s", merged)
		}
		if len(result.Conflicts) != 0 {
			t.Fatalf("a claim race is resolved, not a conflict: %+v", result.Conflicts)
		}
	}
}

func TestMergeIdeasDeferredSeenTakesLarger(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "someday", deferredBlock(1, "2026-12-10T08:00:00Z"), "")
	ours := ideaFixture("2026-12-10T09:00:00Z", "someday", deferredBlock(3, "2026-12-10T09:00:00Z"), "")
	theirs := ideaFixture("2026-12-10T10:00:00Z", "someday", deferredBlock(2, "2026-12-10T10:00:00Z"), "")
	for _, pair := range [][2][]byte{{ours, theirs}, {theirs, ours}} {
		merged := string(mustMerge(t, base, pair[0], pair[1]).Merged)
		if !strings.Contains(merged, "seen: 3") || !strings.Contains(merged, `last_seen_at: "2026-12-10T10:00:00Z"`) {
			t.Fatalf("deferred not merged to the larger seen and later last_seen_at:\n%s", merged)
		}
	}
}

func TestMergeIdeasBothChangedTitleRecordsConflict(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "")
	ours := []byte(strings.Replace(string(ideaFixture("2026-12-10T09:00:00Z", "open", "", "")), "title: Demo", "title: Ours", 1))
	theirs := []byte(strings.Replace(string(ideaFixture("2026-12-10T10:00:00Z", "open", "", "")), "title: Demo", "title: Theirs", 1))
	result := mustMerge(t, base, ours, theirs)
	if !strings.Contains(string(result.Merged), "title: Theirs") {
		t.Fatalf("later side's title not kept:\n%s", result.Merged)
	}
	if len(result.Conflicts) != 1 || result.Conflicts[0].Field != "title" || result.Conflicts[0].Kept != mergedriver.KeptIncoming {
		t.Fatalf("conflicts = %+v, want one title record keeping the incoming side", result.Conflicts)
	}
}

// Blocker (a): one side completed the idea, the other (later) started it.
// The status group is taken whole from the later side: never doing with a
// completion.
func TestMergeIdeasDoneVersusStartKeepsOneStatusGroup(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "")
	done := ideaFixture("2026-12-10T09:00:00Z", "done", doneBlock("2026-12-10T09:00:00Z"), "")
	started := ideaFixture("2026-12-10T10:00:00Z", "doing", claimBlock("s1", "2026-12-10T10:00:00Z"), "")
	for _, pair := range [][2][]byte{{done, started}, {started, done}} {
		result := mustMerge(t, base, pair[0], pair[1])
		merged := string(result.Merged)
		if !strings.Contains(merged, "status: doing") || strings.Contains(merged, "completed_at") || strings.Contains(merged, "completion:") {
			t.Fatalf("status group mixed:\n%s", merged)
		}
		if len(result.Conflicts) != 1 || !strings.HasPrefix(result.Conflicts[0].Field, "status") {
			t.Fatalf("conflicts = %+v, want one status-group record", result.Conflicts)
		}
	}
}

// Blocker (b): one side switched due_date to due_at, the other (later)
// changed due_date: never both due forms.
func TestMergeIdeasDueFormsStayExclusive(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "due_date: \"2026-12-20\"\n", "")
	timed := ideaFixture("2026-12-10T09:00:00Z", "open", "due_at: \"2026-12-21T09:00:00+03:00\"\n", "")
	moved := ideaFixture("2026-12-10T10:00:00Z", "open", "due_date: \"2026-12-22\"\n", "")
	for _, pair := range [][2][]byte{{timed, moved}, {moved, timed}} {
		merged := string(mustMerge(t, base, pair[0], pair[1]).Merged)
		if !strings.Contains(merged, "2026-12-22") || strings.Contains(merged, "due_at") {
			t.Fatalf("due group mixed:\n%s", merged)
		}
	}
}

// Every pair of edits from a table either merges into a file the reader
// accepts or is refused (git records a conflict): never an unreadable file.
func TestMergeIdeasOutputAlwaysReadsBack(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph.")
	sides := map[string][]byte{
		"done":      ideaFixture("2026-12-10T09:00:00Z", "done", doneBlock("2026-12-10T09:00:00Z")+"due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph."),
		"start":     ideaFixture("2026-12-10T09:10:00Z", "doing", claimBlock("s1", "2026-12-10T09:10:00Z")+"due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph."),
		"start2":    ideaFixture("2026-12-10T09:20:00Z", "doing", claimBlock("s2", "2026-12-10T09:20:00Z")+"due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph."),
		"someday":   ideaFixture("2026-12-10T09:30:00Z", "someday", "due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph."),
		"dropped":   ideaFixture("2026-12-10T09:40:00Z", "dropped", "completion_note: no\ndue_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph."),
		"timed":     ideaFixture("2026-12-10T09:50:00Z", "open", "due_at: \"2026-12-21T09:00:00Z\"\nremind_before_minutes: 30\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph."),
		"undated":   ideaFixture("2026-12-10T10:00:00Z", "open", "tags:\n    - a\n", "First paragraph.\n\nSecond paragraph."),
		"tags":      ideaFixture("2026-12-10T10:10:00Z", "open", "due_date: \"2026-12-20\"\ntags:\n    - b\n", "First paragraph.\n\nSecond paragraph."),
		"body1":     ideaFixture("2026-12-10T10:20:00Z", "open", "due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph, edited.\n\nSecond paragraph."),
		"body2":     ideaFixture("2026-12-10T10:30:00Z", "open", "due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph.\n\nSecond paragraph, edited."),
		"bodyclash": ideaFixture("2026-12-10T10:40:00Z", "open", "due_date: \"2026-12-20\"\ntags:\n    - a\n", "First paragraph, other.\n\nSecond paragraph."),
	}
	for oursName, ours := range sides {
		for theirsName, theirs := range sides {
			result, err := mergedriver.MergeIdeas(base, ours, theirs, ideaOptions())
			if err != nil {
				if !errors.Is(err, mergedriver.ErrTextConflict) {
					t.Fatalf("%s x %s refused for a reason other than a body clash: %v", oursName, theirsName, err)
				}
				continue
			}
			if err := fsstore.ValidateIdeaFile(result.Merged, ideaPath); err != nil {
				t.Fatalf("%s x %s merged into an unreadable idea: %v\n%s", oursName, theirsName, err, result.Merged)
			}
		}
	}
}

func TestMergeIdeasRefusesUnreadableResult(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "")
	ours := ideaFixture("2026-12-10T09:00:00Z", "open", "", "x")
	theirs := ideaFixture("2026-12-10T10:00:00Z", "open", "", "")
	opts := mergedriver.Options{Path: ideaPath, ValidateIdea: func([]byte, string) error { return errors.New("refused") }}
	if _, err := mergedriver.MergeIdeas(base, ours, []byte(strings.Replace(string(theirs), "title: Demo", "title: T", 1)), opts); err == nil {
		t.Fatal("a result the validator refuses must be an error")
	}
	if _, err := mergedriver.MergeIdeas(base, ours, theirs, mergedriver.Options{Path: ideaPath}); err == nil {
		t.Fatal("a merge without a validator must be refused")
	}
}

func TestMergeIdeasBodyMergesByLines(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "First paragraph.\n\nSecond paragraph.")
	ours := ideaFixture("2026-12-10T09:00:00Z", "open", "", "First paragraph, ours.\n\nSecond paragraph.")
	theirs := ideaFixture("2026-12-10T10:00:00Z", "open", "", "First paragraph.\n\nSecond paragraph, theirs.")
	merged := string(mustMerge(t, base, ours, theirs).Merged)
	if !strings.Contains(merged, "First paragraph, ours.") || !strings.Contains(merged, "Second paragraph, theirs.") {
		t.Fatalf("body edits of different paragraphs were not combined:\n%s", merged)
	}
	clash := ideaFixture("2026-12-10T10:00:00Z", "open", "", "First paragraph, theirs.\n\nSecond paragraph.")
	if _, err := mergedriver.MergeIdeas(base, ours, clash, ideaOptions()); !errors.Is(err, mergedriver.ErrTextConflict) {
		t.Fatalf("an edit of the same line must be a conflict, got %v", err)
	}
}

func TestMergeLines(t *testing.T) {
	cases := []struct{ base, ours, theirs, want string }{
		{"a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\n", "A\nb\nC\n"},
		{"a\nb\nc\n", "a\nb\nc\nd\n", "x\na\nb\nc\n", "x\na\nb\nc\nd\n"},
		{"a\nb\nc\n", "a\nc\n", "a\nc\n", "a\nc\n"},
		{"a\n\nb\n\nc\n", "a\n\nB\n\nc\n", "a\n\nb\n\nc\nd\n", "a\n\nB\n\nc\nd\n"},
	}
	for _, c := range cases {
		got, err := mergedriver.MergeLines(c.base, c.ours, c.theirs)
		if err != nil || got != c.want {
			t.Fatalf("MergeLines(%q, %q, %q) = %q, %v; want %q", c.base, c.ours, c.theirs, got, err, c.want)
		}
	}
	if _, err := mergedriver.MergeLines("a\nb\n", "x\nb\n", "y\nb\n"); !errors.Is(err, mergedriver.ErrTextConflict) {
		t.Fatalf("same-line edits = %v", err)
	}
}

func TestMergeIdeasTagsUnionMinusRemovals(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "tags:\n    - keep\n    - gone\n", "")
	ours := ideaFixture("2026-12-10T09:00:00Z", "open", "tags:\n    - keep\n    - gone\n    - mine\n", "")
	theirs := ideaFixture("2026-12-10T10:00:00Z", "open", "tags:\n    - keep\n    - yours\n", "")
	result := mustMerge(t, base, ours, theirs)
	merged := string(result.Merged)
	for _, want := range []string{"keep", "mine", "yours"} {
		if !strings.Contains(merged, "- "+want) {
			t.Fatalf("tags lack %q:\n%s", want, merged)
		}
	}
	if strings.Contains(merged, "gone") || len(result.Conflicts) != 0 {
		t.Fatalf("removed tag kept or conflict recorded: %+v\n%s", result.Conflicts, merged)
	}
}

func TestMergeIdeasKeepsUnknownKeys(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "")
	ours := ideaFixture("2026-12-10T09:00:00Z", "open", "future_key: kept\n", "")
	theirs := ideaFixture("2026-12-10T10:00:00Z", "someday", "", "")
	merged := string(mustMerge(t, base, ours, theirs).Merged)
	if !strings.Contains(merged, "future_key: kept") || !strings.Contains(merged, "status: someday") {
		t.Fatalf("merge dropped a side:\n%s", merged)
	}
}

func TestMergeIdeasRejectsNonIdea(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "")
	ours := []byte("<<<<<<< ours\n" + string(base))
	if _, err := mergedriver.MergeIdeas(base, ours, ideaFixture("2026-12-10T10:00:00Z", "someday", "", ""), ideaOptions()); err == nil {
		t.Fatal("a side with conflict markers must make git fall back")
	}
	note := []byte(strings.Replace(string(base), "kind: idea", "kind: note", 1))
	if _, err := mergedriver.MergeIdeas(base, note, ideaFixture("2026-12-10T10:00:00Z", "someday", "", ""), ideaOptions()); err == nil {
		t.Fatal("another kind must be refused")
	}
}

// The idea driver keeps the later side, so its conflict record names the
// kept side instead of always claiming the current value was kept.
func TestWriteConflictNamesTheKeptSide(t *testing.T) {
	dir := t.TempDir()
	path, err := mergedriver.WriteConflict(dir, mergedriver.Conflict{
		Kind: "idea", Field: "title", Ours: "title: Ours", Theirs: "title: Theirs", Kept: mergedriver.KeptIncoming,
	}, time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "The incoming value was kept") || !strings.Contains(text, "## Incoming (kept)") ||
		strings.Contains(text, "Current (kept)") {
		t.Fatalf("conflict record does not name the kept side:\n%s", text)
	}
}

// Re-review item 4: the merged file must belong to the project its path
// names; a merged project_id that differs from the directory is refused.
func TestMergeIdeasRefusesProjectMismatchWithPath(t *testing.T) {
	base := ideaFixture("2026-12-10T08:00:00Z", "open", "", "")
	ours := ideaFixture("2026-12-10T09:00:00Z", "open", "", "")
	theirs := []byte(strings.Replace(string(ideaFixture("2026-12-10T10:00:00Z", "open", "", "")), "project_id: demo", "project_id: other", 1))
	if _, err := mergedriver.MergeIdeas(base, ours, theirs, ideaOptions()); err == nil || !strings.Contains(err.Error(), "other") {
		t.Fatalf("merged project_id other under projects/demo = %v, want a refusal", err)
	}
}
