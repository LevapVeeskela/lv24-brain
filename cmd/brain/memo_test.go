package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memoJSONRow returns data.memo of a --json envelope.
func memoJSONRow(t *testing.T, data map[string]any) map[string]any {
	t.Helper()
	row, ok := data["memo"].(map[string]any)
	if !ok {
		t.Fatalf("data.memo is not an object: %#v", data)
	}
	return row
}

func memoJSONRows(t *testing.T, data map[string]any) []map[string]any {
	t.Helper()
	raw, ok := data["memos"].([]any)
	if !ok {
		t.Fatalf("data.memos is not a list: %#v", data)
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("memo row is not an object: %#v", item)
		}
		rows = append(rows, row)
	}
	return rows
}

// addMemo creates a memo through the real CLI and returns its id.
func (f *ideaFixture) addMemo(flags ...string) string {
	f.t.Helper()
	args := append([]string{"memo", "add", "--config", f.cfg}, flags...)
	out := strings.TrimSpace(ideaCLIOK(f.t, args...))
	fields := strings.Fields(out)
	if len(fields) != 3 || fields[0] != "added" || fields[1] != "memo" {
		f.t.Fatalf("add output = %q, want 'added memo <id>'", out)
	}
	return fields[2]
}

func (f *ideaFixture) memoShowRow(id string) map[string]any {
	f.t.Helper()
	return memoJSONRow(f.t, ideaJSONData(f.t, ideaCLIOK(f.t, "memo", "show", id, "--config", f.cfg, "--json")))
}

func (f *ideaFixture) memoListRows(args ...string) ([]map[string]any, map[string]any) {
	f.t.Helper()
	full := append([]string{"memo", "list", "--config", f.cfg, "--json"}, args...)
	data := ideaJSONData(f.t, ideaCLIOK(f.t, full...))
	return memoJSONRows(f.t, data), data
}

func TestMemoAddHumanAndShow(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	id := f.addMemo("--project", "demo", "--title", "Shopping", "milk", "and", "eggs")
	if !strings.HasPrefix(id, "memo-") {
		t.Fatalf("id = %q, want memo-...", id)
	}
	row := f.memoShowRow(id)
	if row["project_id"] != "demo" || row["title"] != "Shopping" || row["body"] != "milk and eggs" ||
		row["author"] != "human" || row["source"] != "cli" || row["updated_by"] != "human" || row["pinned"] != false {
		t.Fatalf("unexpected row: %#v", row)
	}
	if row["path"] != "projects/demo/memos/"+id+".md" {
		t.Fatalf("path = %v", row["path"])
	}
	out := ideaCLIOK(t, "memo", "show", id, "--config", f.cfg)
	for _, want := range []string{"id: " + id, "title: Shopping", "project: demo", "author: human", "source: cli", "\nmilk and eggs"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show output missing %q:\n%s", want, out)
		}
	}
}

func TestMemoAddJSONEnvelope(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	out := ideaCLIOK(t, "memo", "add", "--config", f.cfg, "--project", "demo", "--pin", "--json", "first line\nsecond")
	row := memoJSONRow(t, ideaJSONData(t, out))
	if row["pinned"] != true || row["body"] != "first line\nsecond" || row["effective_title"] != "first line" {
		t.Fatalf("unexpected row: %#v", row)
	}
}

func TestMemoAddBodyFileAndStdin(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	bodyPath := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(bodyPath, []byte("from file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fromFile := f.addMemo("--project", "demo", "--body-file", bodyPath)
	if got := f.memoShowRow(fromFile)["body"]; got != "from file" {
		t.Fatalf("body-file body = %v", got)
	}
	code, stdout, stderr := runWithInputForTest(t, "piped body\n", "memo", "add", "--config", f.cfg, "--project", "demo", "-")
	if code != 0 {
		t.Fatalf("stdin add exit %d: %s", code, stderr)
	}
	id := strings.Fields(stdout)[2]
	if got := f.memoShowRow(id)["body"]; got != "piped body" {
		t.Fatalf("stdin body = %v", got)
	}
	code, _, stderr = ideaCLI(t, "memo", "add", "--config", f.cfg, "--project", "demo", "--body-file", bodyPath, "also text")
	if code != 2 || !strings.Contains(stderr, "not both") {
		t.Fatalf("text + --body-file: exit %d stderr %q", code, stderr)
	}
	code, _, stderr = ideaCLI(t, "memo", "add", "--config", f.cfg, "--project", "demo")
	if code != 2 {
		t.Fatalf("empty add: exit %d stderr %q", code, stderr)
	}
}

func TestMemoAddPersonalNeedsConfirmation(t *testing.T) {
	f := newIdeaFixture(t)
	code, stdout, stderr := ideaCLI(t, "memo", "add", "--config", f.cfg, "loose thought")
	if code == 0 {
		t.Fatalf("add without personal project succeeded: %s", stdout)
	}
	if !strings.Contains(stderr, "--create-personal") {
		t.Fatalf("stderr lacks --create-personal hint: %q", stderr)
	}
	id := f.addMemo("--create-personal", "loose thought")
	if got := f.memoShowRow(id)["project_id"]; got != "personal" {
		t.Fatalf("project = %v, want personal", got)
	}
}

func TestMemoAddAnchoredToIdea(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	ideaID := f.add("demo", "Ship it")
	id := f.addMemo("--idea", ideaID, "details")
	row := f.memoShowRow(id)
	links, _ := row["links"].(map[string]any)
	if row["project_id"] != "demo" || links["idea"] != ideaID {
		t.Fatalf("unexpected row: %#v", row)
	}
	rows, _ := f.memoListRows("--idea", ideaID)
	if len(rows) != 1 || rows[0]["id"] != id {
		t.Fatalf("list --idea rows: %#v", rows)
	}
	if _, has := rows[0]["body"]; has {
		t.Fatalf("list row must not carry body: %#v", rows[0])
	}
}

func TestMemoListHumanJSONAndFilters(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	pinned := f.addMemo("--project", "demo", "--title", "Pinned one", "--pin", "alpha body")
	plain := f.addMemo("--project", "demo", "--title", "Plain one", "beta body")

	out := ideaCLIOK(t, "memo", "list", "--config", f.cfg, "--project", "demo")
	if !strings.Contains(out, "Pinned one") || !strings.Contains(out, "Plain one") || !strings.Contains(out, "demo") {
		t.Fatalf("list output:\n%s", out)
	}
	if strings.Contains(out, "alpha body") {
		t.Fatalf("list must not print bodies:\n%s", out)
	}

	rows, data := f.memoListRows("--project", "demo")
	if len(rows) != 2 || data["total"] != float64(2) {
		t.Fatalf("rows=%d data=%#v", len(rows), data)
	}
	rows, _ = f.memoListRows("--pinned")
	if len(rows) != 1 || rows[0]["id"] != pinned {
		t.Fatalf("--pinned rows: %#v", rows)
	}
	rows, _ = f.memoListRows("--query", "beta")
	if len(rows) != 1 || rows[0]["id"] != plain {
		t.Fatalf("--query rows: %#v", rows)
	}
	ideaCLIOK(t, "memo", "rm", plain, "--config", f.cfg)
	rows, _ = f.memoListRows("--trashed")
	if len(rows) != 1 || rows[0]["id"] != plain {
		t.Fatalf("--trashed rows: %#v", rows)
	}
	rows, _ = f.memoListRows()
	if len(rows) != 1 || rows[0]["id"] != pinned {
		t.Fatalf("live rows: %#v", rows)
	}
}

func TestMemoListEmptyAndTruncationFooter(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	if out := ideaCLIOK(t, "memo", "list", "--config", f.cfg, "--project", "demo"); strings.TrimSpace(out) != "no memos" {
		t.Fatalf("empty list = %q", out)
	}
	for _, title := range []string{"One", "Two", "Three"} {
		f.addMemo("--project", "demo", "--title", title, "x")
	}
	out := ideaCLIOK(t, "memo", "list", "--config", f.cfg, "--project", "demo", "--limit", "2")
	if !strings.Contains(out, "showing 2 of 3 · --limit 0 for all") {
		t.Fatalf("missing truncation footer:\n%s", out)
	}
	out = ideaCLIOK(t, "memo", "list", "--config", f.cfg, "--project", "demo", "--limit", "0")
	if strings.Contains(out, "showing") || strings.Count(out, "\n") != 3 {
		t.Fatalf("--limit 0 should list all without footer:\n%s", out)
	}
	rows, data := f.memoListRows("--project", "demo", "--limit", "2")
	if len(rows) != 2 || data["total"] != float64(3) {
		t.Fatalf("json limit rows=%d data=%#v", len(rows), data)
	}
	code, _, _ := ideaCLI(t, "memo", "list", "--config", f.cfg, "--limit", "-1")
	if code != 2 {
		t.Fatalf("negative limit exit %d, want 2", code)
	}
}

func TestMemoListReportsProblemFiles(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	f.addMemo("--project", "demo", "--title", "Good", "ok")
	dir := filepath.Join(f.dataDir, "projects", "demo", "memos")
	bad := filepath.Join(dir, "memo-2026-11-28-bad-01JXXXXXXXXXXXXXXXXXXXXXXX.md")
	if err := os.WriteFile(bad, []byte("---\nnot: [valid\n---\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := ideaCLIOK(t, "memo", "list", "--config", f.cfg, "--project", "demo")
	if !strings.Contains(out, "PROBLEMS (1)") || !strings.Contains(out, "projects/demo/memos/memo-2026-11-28-bad-") {
		t.Fatalf("problem section missing:\n%s", out)
	}
	_, data := f.memoListRows("--project", "demo")
	problems, _ := data["problems"].([]any)
	if len(problems) != 1 {
		t.Fatalf("json problems: %#v", data["problems"])
	}
}

func TestMemoEditAndRevisionConflict(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	id := f.addMemo("--project", "demo", "--title", "Old", "old body")

	bodyPath := filepath.Join(t.TempDir(), "new.md")
	if err := os.WriteFile(bodyPath, []byte("new body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := ideaCLIOK(t, "memo", "edit", id, "--config", f.cfg, "--title", "New", "--body-file", bodyPath)
	if strings.TrimSpace(out) != "updated memo "+id {
		t.Fatalf("edit output = %q", out)
	}
	row := f.memoShowRow(id)
	if row["title"] != "New" || row["body"] != "new body" {
		t.Fatalf("unexpected row: %#v", row)
	}

	code, _, stderr := ideaCLI(t, "memo", "edit", id, "--config", f.cfg, "--title", "Stale", "--expected-updated-at", "2000-01-01T00:00:00Z")
	if code != 1 || !strings.Contains(stderr, "changed since it was read") || !strings.Contains(stderr, "--expected-updated-at") {
		t.Fatalf("stale edit: exit %d stderr %q", code, stderr)
	}
	if got := f.memoShowRow(id)["title"]; got != "New" {
		t.Fatalf("stale edit wrote: %v", got)
	}
	current := f.memoShowRow(id)["updated_at"].(string)
	ideaCLIOK(t, "memo", "edit", id, "--config", f.cfg, "--title", "Fresh", "--expected-updated-at", current)
	if got := f.memoShowRow(id)["title"]; got != "Fresh" {
		t.Fatalf("title = %v", got)
	}

	code, _, _ = ideaCLI(t, "memo", "edit", id, "--config", f.cfg)
	if code != 2 {
		t.Fatalf("edit without change exit %d, want 2", code)
	}
	code, _, _ = ideaCLI(t, "memo", "edit", id, "--config", f.cfg, "--title", "x", "--expected-updated-at", "yesterday")
	if code != 2 {
		t.Fatalf("bad --expected-updated-at exit %d, want 2", code)
	}
	data := ideaJSONData(t, ideaCLIOK(t, "memo", "edit", id, "--config", f.cfg, "--title", "J", "--json"))
	if memoJSONRow(t, data)["title"] != "J" {
		t.Fatalf("json edit: %#v", data)
	}
}

func TestMemoTrashAndRestore(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	id := f.addMemo("--project", "demo", "--title", "Doomed", "x")
	out := ideaCLIOK(t, "memo", "rm", id, "--config", f.cfg)
	if strings.TrimSpace(out) != "trashed memo "+id {
		t.Fatalf("rm output = %q", out)
	}
	if code, _, _ := ideaCLI(t, "memo", "show", id, "--config", f.cfg); code == 0 {
		t.Fatalf("show of a trashed memo succeeded")
	}
	out = ideaCLIOK(t, "memo", "restore", id, "--config", f.cfg)
	if strings.TrimSpace(out) != "restored memo "+id {
		t.Fatalf("restore output = %q", out)
	}
	if f.memoShowRow(id)["title"] != "Doomed" {
		t.Fatalf("restored memo missing")
	}
	data := ideaJSONData(t, ideaCLIOK(t, "memo", "rm", id, "--config", f.cfg, "--json"))
	if data["id"] != id || data["trashed"] != true {
		t.Fatalf("rm json: %#v", data)
	}
	data = ideaJSONData(t, ideaCLIOK(t, "memo", "restore", id, "--config", f.cfg, "--json"))
	if memoJSONRow(t, data)["id"] != id {
		t.Fatalf("restore json: %#v", data)
	}
	if code, _, _ := ideaCLI(t, "memo", "rm", "memo-nope", "--config", f.cfg); code == 0 {
		t.Fatalf("rm of unknown id succeeded")
	}
}

func TestMemoPinAndUnpin(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	id := f.addMemo("--project", "demo", "--title", "Pin me", "x")
	out := ideaCLIOK(t, "memo", "pin", id, "--config", f.cfg)
	if strings.TrimSpace(out) != "updated memo "+id {
		t.Fatalf("pin output = %q", out)
	}
	if f.memoShowRow(id)["pinned"] != true {
		t.Fatalf("memo not pinned")
	}
	data := ideaJSONData(t, ideaCLIOK(t, "memo", "unpin", id, "--config", f.cfg, "--json"))
	if memoJSONRow(t, data)["pinned"] != false {
		t.Fatalf("unpin json: %#v", data)
	}
	if f.memoShowRow(id)["pinned"] != false {
		t.Fatalf("memo still pinned")
	}
}

func TestMemoUsageAndUnknownAction(t *testing.T) {
	if code, _, stderr := ideaCLI(t, "memo"); code != 2 || !strings.Contains(stderr, "brain memo <action>") {
		t.Fatalf("no action: exit %d stderr %q", code, stderr)
	}
	if code, stdout, _ := ideaCLI(t, "memo", "help"); code != 0 || !strings.Contains(stdout, "pin") {
		t.Fatalf("help: exit %d stdout %q", code, stdout)
	}
	if code, _, _ := ideaCLI(t, "memo", "bogus"); code != 2 {
		t.Fatalf("unknown action exit %d, want 2", code)
	}
}

func TestMemoErrorsNeverEchoBody(t *testing.T) {
	f := newIdeaFixture(t)
	secret := "BODY-CANARY-zzzzzzzzzz"
	_, stdout, stderr := ideaCLI(t, "memo", "add", "--config", f.cfg, "--project", "nope", secret)
	if strings.Contains(stdout+stderr, secret) {
		t.Fatalf("body leaked into output: %q %q", stdout, stderr)
	}
}

// TestMemoAddIdeaWithMismatchedProject pins the anchor rule on the CLI: an
// --idea of another project together with --project is refused with the
// memo.links.idea validation error, and no memo is written.
func TestMemoAddIdeaWithMismatchedProject(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	f.register("demo")
	f.register("other")
	ideaID := f.add("demo", "Ship it")

	// Act
	code, stdout, stderr := ideaCLI(t, "memo", "add", "--config", f.cfg, "--project", "other", "--idea", ideaID, "details")

	// Assert
	if code == 0 {
		t.Fatalf("mismatched --idea/--project succeeded: %s", stdout)
	}
	if !strings.Contains(stderr, "memo.links.idea") || !strings.Contains(stderr, "belongs to project demo, not other") {
		t.Fatalf("stderr = %q, want the memo.links.idea error", stderr)
	}
	if rows, _ := f.memoListRows("--project", "other"); len(rows) != 0 {
		t.Fatalf("a memo was written: %#v", rows)
	}
}

// TestMemoAddOversizedBodyFailsFast pins the CLI read cap: a body file far
// over the 64 KiB memo limit stops at the cap (just above 64 KiB) with a clear
// message instead of reading megabytes first.
func TestMemoAddOversizedBodyFailsFast(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	f.register("demo")
	bodyPath := filepath.Join(t.TempDir(), "big.md")
	if err := os.WriteFile(bodyPath, []byte(strings.Repeat("x", 200<<10)), 0o600); err != nil {
		t.Fatalf("write body: %v", err)
	}

	// Act
	code, _, stderr := ideaCLI(t, "memo", "add", "--config", f.cfg, "--project", "demo", "--body-file", bodyPath)

	// Assert
	if code == 0 {
		t.Fatalf("oversized body accepted")
	}
	if !strings.Contains(stderr, "larger than") || !strings.Contains(stderr, "65536") {
		t.Fatalf("stderr = %q, want the read-cap message naming the 65536-byte memo limit", stderr)
	}
}

// TestShowTrashedRecordHintsRestore pins the trash hint: `brain memo show` and
// `brain idea show` of a trashed id say it is in the trash and name the
// restore command instead of a generic not-found.
func TestShowTrashedRecordHintsRestore(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	f.register("demo")
	memoID := f.addMemo("--project", "demo", "trash me")
	ideaID := f.add("demo", "Trash me too")
	ideaCLIOK(t, "memo", "rm", memoID, "--config", f.cfg)
	ideaCLIOK(t, "idea", "rm", ideaID, "--config", f.cfg)

	for kind, id := range map[string]string{"memo": memoID, "idea": ideaID} {
		// Act
		code, _, stderr := ideaCLI(t, kind, "show", id, "--config", f.cfg)

		// Assert
		if code == 0 {
			t.Fatalf("%s show of a trashed id succeeded", kind)
		}
		want := "use `brain " + kind + " restore " + id + "`"
		if !strings.Contains(stderr, "in the trash") || !strings.Contains(stderr, want) {
			t.Fatalf("%s show stderr = %q, want the trash hint %q", kind, stderr, want)
		}
	}
}
