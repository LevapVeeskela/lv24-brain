package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Acceptance 2-6 through the real CLI on a temporary local brain.
func TestIdeaBacklogCLIFlow(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("alpha")
	someday := f.add("alpha", "Rework the export filter for invoices", "--priority", "normal")
	ideaCLIOK(t, "idea", "edit", someday, "--status", "someday", "--config", f.cfg)
	task := f.add("alpha", "Add the retry to the sync loop")

	// match (acceptance 2): the someday idea is found, unrelated text finds nothing.
	out := ideaCLIOK(t, "idea", "match", "rework the export filter", "--project", "alpha", "--config", f.cfg)
	if !strings.Contains(out, someday) || !strings.Contains(out, "someday") {
		t.Fatalf("match output = %q, want %s", out, someday)
	}
	if out := ideaCLIOK(t, "idea", "match", "quantum gardening tulips", "--project", "alpha", "--config", f.cfg); !strings.Contains(out, "no matching backlog item") {
		t.Fatalf("unrelated match = %q", out)
	}

	// start (acceptance 3): a second session is refused and told the holder.
	ideaCLIOK(t, "idea", "start", task, "--session", "sess-one", "--harness", "claude", "--config", f.cfg)
	code, _, stderr := ideaCLI(t, "idea", "start", task, "--session", "sess-two", "--config", f.cfg)
	if code != 1 || !strings.Contains(stderr, "sess-one") || !strings.Contains(stderr, "--take-over") {
		t.Fatalf("second start exit %d: %s", code, stderr)
	}

	// done (acceptance 5): only the holder, recorded unconfirmed.
	code, _, stderr = ideaCLI(t, "idea", "done", task, "--session", "sess-two", "--config", f.cfg)
	if code != 1 || !strings.Contains(stderr, "started itself") {
		t.Fatalf("done by another session exit %d: %s", code, stderr)
	}
	row := ideaJSONRow(t, ideaJSONData(t, ideaCLIOK(t, "idea", "done", task, "--session", "sess-one",
		"--commit", "abc1234", "--json", "--config", f.cfg)))
	completion, _ := row["completion"].(map[string]any)
	if completion["by"] != "agent" || completion["confirmed"] != false || completion["commit"] != "abc1234" {
		t.Fatalf("completion = %v", row["completion"])
	}
	code, _, stderr = ideaCLI(t, "idea", "confirm", task, "--session", "sess-one", "--config", f.cfg)
	if code != 1 || !strings.Contains(stderr, "owner action") {
		t.Fatalf("confirm by a session exit %d: %s", code, stderr)
	}

	// defer (acceptance 4): session and why are required; a duplicate names the existing id.
	if code, _, _ := ideaCLI(t, "idea", "defer", "Cache lookups", "--why", "x", "--project", "alpha", "--config", f.cfg); code != 2 {
		t.Fatalf("defer without --session exit %d", code)
	}
	deferred := ideaCLIOK(t, "idea", "defer", "Cache the registry lookups", "--why", "seen while profiling",
		"--session", "sess-one", "--project", "alpha", "--config", f.cfg)
	if !strings.HasPrefix(deferred, "deferred idea ") {
		t.Fatalf("defer output = %q", deferred)
	}
	deferredID := strings.TrimSpace(strings.TrimPrefix(deferred, "deferred idea "))
	again := ideaCLIOK(t, "idea", "defer", "cache the registry lookups", "--why", "again",
		"--session", "sess-two", "--project", "alpha", "--config", f.cfg)
	if !strings.Contains(again, "already in the backlog: idea "+deferredID) {
		t.Fatalf("duplicate defer = %q", again)
	}

	// plan (acceptance 6) in text and JSON.
	text := ideaCLIOK(t, "plan", "alpha", "--config", f.cfg)
	for _, want := range []string{"alpha — backlog", "In work (0)", "Later (2)", "From agents (1)",
		"Done by agents, unconfirmed (1)", "Inbox", "State", "Stuck            none"} {
		if !strings.Contains(text, want) {
			t.Fatalf("plan lacks %q:\n%s", want, text)
		}
	}
	plan := ideaJSONData(t, ideaCLIOK(t, "plan", "alpha", "--json", "--config", f.cfg))
	if plan["project_id"] != "alpha" || plan["later"] != float64(2) || len(plan["unconfirmed"].([]any)) != 1 {
		t.Fatalf("plan json = %v", plan)
	}

	// review shows the backlog sections; the owner confirms and accepts.
	review := ideaJSONData(t, ideaCLIOK(t, "idea", "review", "--project", "alpha", "--json", "--config", f.cfg))
	if len(review["from_agents"].([]any)) != 1 || len(review["unconfirmed"].([]any)) != 1 {
		t.Fatalf("review json = %v", review)
	}
	if out := ideaCLIOK(t, "idea", "confirm", "--all", "--project", "alpha", "--config", f.cfg); !strings.Contains(out, "confirmed 1, skipped 0") {
		t.Fatalf("owner confirm = %q", out)
	}
	if out := ideaCLIOK(t, "idea", "accept", deferredID, "--config", f.cfg); !strings.Contains(out, "accepted 1, skipped 0") {
		t.Fatalf("owner accept = %q", out)
	}
	if code, _, _ := ideaCLI(t, "idea", "accept", "--all", "--config", f.cfg); code != 2 {
		t.Fatalf("accept --all without --project exit %d", code)
	}
}

// Review item 7: BRAIN_SESSION_ID / BRAIN_HARNESS stand in for absent flags;
// an explicit flag wins and an explicit --session "" is the owner.
func TestIdeaCLISessionFromEnvironment(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("alpha")
	task := f.add("alpha", "Add the retry to the sync loop")
	t.Setenv(envBrainSessionID, "sess-env")
	t.Setenv(envBrainHarness, "codex")
	row := ideaJSONRow(t, ideaJSONData(t, ideaCLIOK(t, "idea", "start", task, "--json", "--config", f.cfg)))
	claim, _ := row["claim"].(map[string]any)
	if claim["session"] != "sess-env" || claim["harness"] != "codex" {
		t.Fatalf("claim from the environment = %v", row["claim"])
	}
	code, _, stderr := ideaCLI(t, "idea", "confirm", task, "--config", f.cfg)
	if code != 1 || !strings.Contains(stderr, "owner action") {
		t.Fatalf("confirm with BRAIN_SESSION_ID exit %d: %s", code, stderr)
	}
	code, _, stderr = ideaCLI(t, "idea", "release", task, "--session", "sess-flag", "--config", f.cfg)
	if code != 1 || !strings.Contains(stderr, "sess-env") {
		t.Fatalf("an explicit --session must win over the environment: exit %d: %s", code, stderr)
	}
	row = ideaJSONRow(t, ideaJSONData(t, ideaCLIOK(t, "idea", "release", task, "--session", "", "--json", "--config", f.cfg)))
	if row["status"] != "open" || row["claim"] != nil {
		t.Fatalf("owner release (--session \"\") = %v", row)
	}
}

// Review items 6 and 12: a session cannot strip another session's live claim
// from the CLI; the owner can; defer reads its body with --body-file -.
func TestIdeaCLIClaimGuardAndDeferBody(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("alpha")
	task := f.add("alpha", "Add the retry to the sync loop")
	ideaCLIOK(t, "idea", "start", task, "--session", "sess-one", "--config", f.cfg)
	for _, args := range [][]string{
		{"idea", "edit", task, "--status", "open"},
		{"idea", "drop", task},
		{"idea", "reopen", task},
		{"idea", "snooze", task, "--until", "2026-12-30"},
		{"idea", "rm", task},
	} {
		code, _, stderr := ideaCLI(t, append(args, "--session", "sess-two", "--config", f.cfg)...)
		if code != 1 || !strings.Contains(stderr, "sess-one") {
			t.Fatalf("%v by another session exit %d: %s", args, code, stderr)
		}
	}
	ideaCLIOK(t, "idea", "drop", task, "--config", f.cfg)

	code, stdout, stderr := runWithInputForTest(t, "Seen while profiling the sync loop.\n",
		"idea", "defer", "Cache the registry lookups", "--why", "slow sync", "--body-file", "-",
		"--session", "sess-one", "--project", "alpha", "--json", "--config", f.cfg)
	if code != 0 {
		t.Fatalf("defer --body-file - exit %d: %s", code, stderr)
	}
	id, _ := ideaJSONRow(t, ideaJSONData(t, stdout))["id"].(string)
	shown := ideaCLIOK(t, "idea", "show", id, "--config", f.cfg)
	if !strings.Contains(shown, "Seen while profiling the sync loop.") {
		t.Fatalf("deferred body missing:\n%s", shown)
	}
}

// Re-review item 1: with BRAIN_SESSION_ID set, edit --status doing/done is
// refused; the owner (--session "") may still do it.
func TestIdeaCLIAgentStatusEditRefused(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("alpha")
	task := f.add("alpha", "Add the retry to the sync loop")
	t.Setenv(envBrainSessionID, "sess-env")
	for _, status := range []string{"doing", "done"} {
		code, _, stderr := ideaCLI(t, "idea", "edit", task, "--status", status, "--config", f.cfg)
		if code == 0 || !strings.Contains(stderr, "not a status edit") {
			t.Fatalf("edit --status %s as an agent exit %d: %s", status, code, stderr)
		}
	}
	row := ideaJSONRow(t, ideaJSONData(t, ideaCLIOK(t, "idea", "edit", task, "--status", "done", "--session", "", "--json", "--config", f.cfg)))
	if row["status"] != "done" {
		t.Fatalf("owner edit = %v", row)
	}
}

// The stale-index note is printed after the matches too, not only when there
// are none.
func TestIdeaMatchPrintsTheStaleNoteWithMatches(t *testing.T) {
	cfgPath, dataDir, _ := sessionEventFixture(t, "")
	id := backlogAdd(t, cfgPath, "demo", "Rework the export filter for CSV files")
	backlogRun(t, "search", "export filter", "--config", cfgPath)
	if err := os.WriteFile(filepath.Join(dataDir, "index", "dirty"), []byte("test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := backlogRun(t, "idea", "match", "rework the export filter", "--project", "demo", "--config", cfgPath)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 || !strings.Contains(lines[0], id) || lines[len(lines)-1] != "note: index is stale; results may miss recent ideas" {
		t.Fatalf("match output = %q", out)
	}
}

// A bulk confirm reports each id: an idea of a protected project is skipped
// as "protected" and the others are confirmed.
func TestIdeaConfirmSkipsProtectedIdeas(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("alpha")
	f.register("beta")
	agentDone := func(project, title string) string {
		id := f.add(project, title)
		ideaCLIOK(t, "idea", "start", id, "--session", "sess-one", "--harness", "claude", "--config", f.cfg)
		ideaCLIOK(t, "idea", "done", id, "--session", "sess-one", "--commit", "abc1234", "--config", f.cfg)
		return id
	}
	a, b, c := agentDone("alpha", "First work"), agentDone("beta", "Protected work"), agentDone("alpha", "Third work")
	raw, err := os.ReadFile(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cfg, append(raw, []byte("\nlimits:\n  protected_projects: [beta]\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out := ideaCLIOK(t, "idea", "confirm", a, b, c, "--config", f.cfg)
	if !strings.Contains(out, "skipped "+b+": protected") || !strings.Contains(out, "confirmed 2, skipped 1") {
		t.Fatalf("confirm output = %q", out)
	}
}
