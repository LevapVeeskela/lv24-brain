package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Takeaway texts of the CLI tests. The paraphrase differs from the first by
// one word, so the matcher reads it as a repeat.
const (
	reflectTriggerA        = "Running the Postgres integration test packages of the store in parallel"
	reflectRecommendA      = "Run the Postgres store packages one at a time with go test -p 1 to avoid deadlocks"
	reflectTriggerB        = "Editing a generated OpenAPI document by hand before the contract test"
	reflectRecommendB      = "Regenerate the operations list with the update flag and review the diff"
	reflectTriggerParaphr  = "Running the Postgres integration test packages of the store concurrently"
	reflectContradictTrig  = "Running the Postgres integration test packages of the store in parallel"
	reflectContradictRecom = "Do not run the Postgres store packages one at a time with go test -p 1 to avoid deadlocks"
)

// reflectDraftJSON is one takeaway draft citing a commit and, when given, a
// session as evidence.
func reflectDraftJSON(polarity, trigger, recommendation, session string) string {
	evidence := []map[string]string{{"kind": "commit", "id": "abcdef1"}}
	if session != "" {
		evidence = append(evidence, map[string]string{"kind": "session", "id": session})
	}
	data, _ := json.Marshal(map[string]any{
		"polarity": polarity, "category": "tooling", "trigger": trigger,
		"recommendation": recommendation, "evidence": evidence,
	})
	return string(data)
}

func writeReflectFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "takeaways.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// reflectSession stores one more open session of project alpha.
func reflectSession(t *testing.T, f *ideaFixture, harness, native string) domain.Session {
	t.Helper()
	store, err := fsstore.New(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	session, ok, err := store.CreateSession(context.Background(), domain.Session{ProjectID: "alpha", Harness: harness,
		NativeID: native, Machine: "host-a", MachineID: cliSessionMachine,
		StartedAt: time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second), Capture: domain.CaptureMetadata,
		Counters: domain.SessionCounters{Prompts: 1, ToolCalls: 9}})
	if err != nil || !ok {
		t.Fatalf("CreateSession: %v %v", ok, err)
	}
	return session
}

func reflectSubmitJSON(t *testing.T, f *ideaFixture, path string, flags ...string) map[string]any {
	t.Helper()
	args := append([]string{"reflect", "submit", "--config", f.cfg, "--project", "alpha", "--file", path, "--json"}, flags...)
	return ideaJSONData(t, ideaCLIOK(t, args...))
}

func reflectItems(t *testing.T, data map[string]any) []map[string]any {
	t.Helper()
	raw, ok := data["items"].([]any)
	if !ok {
		t.Fatalf("data.items is not a list: %#v", data)
	}
	items := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		items = append(items, item.(map[string]any))
	}
	return items
}

func takeawayRows(t *testing.T, f *ideaFixture, args ...string) []map[string]any {
	t.Helper()
	full := append([]string{"takeaway", "list", "--config", f.cfg, "--json"}, args...)
	data := ideaJSONData(t, ideaCLIOK(t, full...))
	raw, ok := data["takeaways"].([]any)
	if !ok {
		t.Fatalf("data.takeaways is not a list: %#v", data)
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		rows = append(rows, item.(map[string]any))
	}
	return rows
}

func setReflectConfig(t *testing.T, f *ideaFixture, mutate func(*config.BrainConfig)) {
	t.Helper()
	loaded, err := config.Load(f.cfg)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	mutate(&loaded)
	if err := config.Save(f.cfg, loaded); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
}

// submitTwo stores two takeaways for the alpha session and returns their ids.
func submitTwo(t *testing.T, f *ideaFixture, alpha domain.Session) (string, string) {
	t.Helper()
	path := writeReflectFile(t, `{"session_id":"`+alpha.ID+`","harness":"claude","outcome":"success",`+
		`"note":"store tests fixed","model":"model-a","takeaways":[`+
		reflectDraftJSON("negative", reflectTriggerA, reflectRecommendA, alpha.ID)+`,`+
		reflectDraftJSON("positive", reflectTriggerB, reflectRecommendB, "")+`]}`)
	data := reflectSubmitJSON(t, f, path)
	items := reflectItems(t, data)
	if len(items) != 2 || items[0]["status"] != "created" || items[1]["status"] != "created" {
		t.Fatalf("items = %v", items)
	}
	return items[0]["id"].(string), items[1]["id"].(string)
}

// Acceptance 1: prepare then submit with two takeaways creates two proposed
// files with resolvable evidence.
func TestReflectPrepareThenSubmitCreatesTwoProposedTakeaways(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)

	// Act
	pack := ideaJSONData(t, ideaCLIOK(t, "reflect", "prepare", "--config", f.cfg, "--project", "alpha",
		"--session", alpha.ID, "--harness", "claude", "--json"))
	text := ideaCLIOK(t, "reflect", "prepare", "--config", f.cfg, "--project", "alpha",
		"--session", alpha.ID, "--harness", "claude")
	first, second := submitTwo(t, f, alpha)

	// Assert
	if pack["project_id"] != "alpha" || pack["pack"].(map[string]any)["session_found"] != true {
		t.Fatalf("pack = %v", pack)
	}
	if !strings.Contains(text, "brain reflect submit --file") || !strings.Contains(text, "takeaway schema") {
		t.Fatalf("prepare text = %s", text)
	}
	rows := takeawayRows(t, f, "--project", "alpha")
	if len(rows) != 2 {
		t.Fatalf("rows = %v", rows)
	}
	for _, row := range rows {
		if row["status"] != "proposed" || row["origin"] != "agent" || row["session"] != alpha.ID || row["model"] != "model-a" {
			t.Fatalf("row = %v", row)
		}
		if _, err := os.Stat(filepath.Join(f.dataDir, filepath.FromSlash(row["path"].(string)))); err != nil {
			t.Fatalf("takeaway file: %v", err)
		}
	}
	shown := ideaJSONData(t, ideaCLIOK(t, "takeaway", "show", first, "--config", f.cfg, "--json"))["takeaway"].(map[string]any)
	evidence := shown["evidence"].([]any)
	if len(evidence) != 2 || evidence[1].(map[string]any)["id"] != alpha.ID {
		t.Fatalf("evidence = %v", evidence)
	}
	if detail := ideaCLIOK(t, "takeaway", "show", second, "--config", f.cfg); !strings.Contains(detail, "recommendation: "+reflectRecommendB) {
		t.Fatalf("show = %s", detail)
	}
}

func TestReflectSubmitReadsStdinAndFlagsOverrideTheFile(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	input := `{"outcome":"failed","takeaways":[` + reflectDraftJSON("negative", reflectTriggerA, reflectRecommendA, "") + `]}`

	// Act
	code, stdout, stderr := runWithInputForTest(t, input, "reflect", "submit", "--config", f.cfg, "--project", "alpha",
		"--file", "-", "--session", alpha.ID, "--harness", "claude", "--outcome", "partial", "--note", "half done")

	// Assert
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{"1 created, 0 reinforced, 0 refused", "1. created tk-", "outcome stored: partial"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout misses %q:\n%s", want, stdout)
		}
	}
}

func TestReflectSubmitRefusesUnknownFieldsBeforeWriting(t *testing.T) {
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	draft := reflectDraftJSON("negative", reflectTriggerA, reflectRecommendA, "")
	cases := map[string]string{
		"origin":      `{"origin":"human","takeaways":[` + draft + `]}`,
		"reviewer":    `{"reviewer":"human","takeaways":[` + draft + `]}`,
		"item status": `{"takeaways":[` + strings.Replace(draft, `{`, `{"status":"accepted",`, 1) + `]}`,
		"item seen":   `{"takeaways":[` + strings.Replace(draft, `{`, `{"seen":7,`, 1) + `]}`,
		"trailing":    `{"takeaways":[]} {}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runForTest(t, "reflect", "submit", "--config", f.cfg, "--project", "alpha",
				"--file", writeReflectFile(t, content), "--session", alpha.ID, "--harness", "claude")
			if code != 2 || !strings.Contains(stderr, "takeaways file") {
				t.Fatalf("exit %d: %s", code, stderr)
			}
		})
	}
	if rows := takeawayRows(t, f, "--project", "alpha"); len(rows) != 0 {
		t.Fatalf("rows = %v", rows)
	}
}

// Acceptance 3: a takeaway without evidence, or with an unknown polarity, is
// refused with a stable code.
func TestReflectSubmitRefusesItemsWithStableCodes(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	noEvidence := `{"polarity":"negative","category":"tooling","trigger":"` + reflectTriggerA +
		`","recommendation":"` + reflectRecommendA + `","evidence":[]}`
	unknown := reflectDraftJSON("sideways", reflectTriggerB, reflectRecommendB, "")
	path := writeReflectFile(t, `{"takeaways":[`+noEvidence+`,`+unknown+`]}`)

	// Act
	code, stdout, stderr := runForTest(t, "reflect", "submit", "--config", f.cfg, "--project", "alpha",
		"--file", path, "--session", alpha.ID, "--harness", "claude")

	// Assert: every item refused is exit 1; the codes are printed per item.
	if code != 1 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "1. refused missing_evidence: ") || !strings.Contains(stdout, "2. refused unknown_polarity: ") {
		t.Fatalf("stdout = %s", stdout)
	}

	// One stored item next to a refused one is a success.
	mixed := writeReflectFile(t, `{"takeaways":[`+unknown+`,`+reflectDraftJSON("negative", reflectTriggerA, reflectRecommendA, "")+`]}`)
	data := reflectSubmitJSON(t, f, mixed, "--session", alpha.ID, "--harness", "claude")
	if data["created"] != float64(1) || data["refused"] != float64(1) {
		t.Fatalf("mixed = %v", data)
	}
}

func TestReflectExitCodesSeparateValidationFromRuntime(t *testing.T) {
	f := newIdeaFixture(t)
	alpha, beta := seedCLISessions(t, f)
	empty := writeReflectFile(t, `{"takeaways":[]}`)

	cases := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"missing file", []string{"reflect", "submit", "--project", "alpha", "--session", alpha.ID, "--harness", "claude"}, 2, "--file is required"},
		{"missing harness", []string{"reflect", "prepare", "--project", "alpha", "--session", alpha.ID}, 2, "--session and --harness are required"},
		{"unreadable file", []string{"reflect", "submit", "--project", "alpha", "--file", filepath.Join(t.TempDir(), "none.json"),
			"--session", alpha.ID, "--harness", "claude"}, 2, "--file"},
		{"session of another harness", []string{"reflect", "submit", "--project", "alpha", "--file", empty,
			"--session", alpha.ID, "--harness", "codex"}, 2, "session_mismatch: "},
		{"session of another project", []string{"reflect", "submit", "--project", "alpha", "--file", empty,
			"--session", beta.ID, "--harness", "codex"}, 0, ""},
		{"unknown project", []string{"reflect", "prepare", "--project", "ghost", "--session", alpha.ID, "--harness", "claude"}, 2, "ghost"},
		{"unknown action", []string{"reflect", "judge"}, 2, "unknown action"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			code, _, stderr := runForTest(t, append(test.args, "--config", f.cfg)...)
			if code != test.code || !strings.Contains(stderr, test.want) {
				t.Fatalf("exit %d, stderr %q; want %d and %q", code, stderr, test.code, test.want)
			}
		})
	}

	setReflectConfig(t, f, func(cfg *config.BrainConfig) { cfg.Reflection.Mode = config.ReflectionModeOff })
	code, _, stderr := runForTest(t, "reflect", "prepare", "--config", f.cfg, "--project", "alpha",
		"--session", alpha.ID, "--harness", "claude")
	if code != 2 || !strings.HasPrefix(stderr, "brain reflect prepare: reflection_off: ") {
		t.Fatalf("reflection off: exit %d, %q", code, stderr)
	}
}

// Acceptance 2: a paraphrase from a later session reinforces the takeaway
// and creates no new file.
func TestReflectParaphraseFromALaterSessionReinforces(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	first, _ := submitTwo(t, f, alpha)
	later := reflectSession(t, f, "claude", "native-later")
	path := writeReflectFile(t, `{"takeaways":[`+reflectDraftJSON("negative", reflectTriggerParaphr, reflectRecommendA, "")+`]}`)

	// Act
	data := reflectSubmitJSON(t, f, path, "--session", later.ID, "--harness", "claude")

	// Assert
	items := reflectItems(t, data)
	if len(items) != 1 || items[0]["status"] != "reinforced" || items[0]["id"] != first {
		t.Fatalf("items = %v", items)
	}
	rows := takeawayRows(t, f, "--project", "alpha", "--polarity", "negative")
	if len(rows) != 1 || rows[0]["seen"] != float64(2) {
		t.Fatalf("rows = %v", rows)
	}
}

func TestReflectFeedbackCountsVotes(t *testing.T) {
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	first, _ := submitTwo(t, f, alpha)

	out := ideaCLIOK(t, "reflect", "feedback", first, "--helpful", "--config", f.cfg, "--project", "alpha",
		"--session", alpha.ID, "--harness", "claude")
	// One session votes on one takeaway once (spec S2 §11.7): the second
	// vote comes from a later session, and a repeat is refused.
	later := reflectSession(t, f, "claude", "native-feedback")
	data := ideaJSONData(t, ideaCLIOK(t, "reflect", "feedback", first, "--unhelpful", "--config", f.cfg,
		"--project", "alpha", "--session", later.ID, "--harness", "claude", "--json"))
	if code, _, stderr := runForTest(t, "reflect", "feedback", first, "--helpful", "--config", f.cfg, "--project", "alpha",
		"--session", alpha.ID, "--harness", "claude"); code != 2 || !strings.Contains(stderr, "already_voted") {
		t.Fatalf("repeat vote: exit %d (%s)", code, stderr)
	}

	if !strings.Contains(out, "helpful up 1, down 0") {
		t.Fatalf("out = %s", out)
	}
	if helpful := data["helpful"].(map[string]any); helpful["up"] != float64(1) || helpful["down"] != float64(1) {
		t.Fatalf("data = %v", data)
	}
	for _, args := range [][]string{
		{first, "--helpful", "--unhelpful"},
		{first},
		{first, "--helpful", "--session", alpha.ID},
		{first, "--helpful", "--harness", "claude"},
		{first, "--helpful"},
		{"--helpful", "--session", alpha.ID, "--harness", "claude"},
	} {
		full := append([]string{"reflect", "feedback", "--config", f.cfg, "--project", "alpha"}, args...)
		if code, _, stderr := runForTest(t, full...); code != 2 {
			t.Fatalf("%v: exit %d (%s)", args, code, stderr)
		}
	}
	if _, _, stderr := runForTest(t, "reflect", "feedback", first, "--helpful", "--config", f.cfg, "--project", "alpha"); !strings.Contains(stderr, "--session and --harness are required") {
		t.Fatalf("session-less vote: %s", stderr)
	}
	if code, _, stderr := runForTest(t, "reflect", "feedback", "tk-bogus", "--helpful", "--config", f.cfg, "--project", "alpha",
		"--session", alpha.ID, "--harness", "claude"); code != 2 ||
		!strings.Contains(stderr, "invalid_id") {
		t.Fatalf("bad id: exit %d (%s)", code, stderr)
	}
}

// Acceptance 4: with quarantine on, a proposed takeaway is absent from
// session start; after accept it appears; after retire it disappears.
func TestTakeawayReviewDrivesSessionLessons(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	setReflectConfig(t, f, func(cfg *config.BrainConfig) { cfg.Security.QuarantineAgent = true })
	first, second := submitTwo(t, f, alpha)
	lessons := func() []string {
		t.Helper()
		_, application, closeApp, code := newIdeaApp(f.cfg, os.Stderr, "test")
		if code != 0 {
			t.Fatal("newIdeaApp failed")
		}
		defer closeApp()
		list, err := application.SessionLessons(context.Background(), app.SessionLessonsOptions{ProjectID: "alpha", Harness: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(list))
		for _, lesson := range list {
			ids = append(ids, lesson.ID)
		}
		return ids
	}

	// Act and assert
	if ids := lessons(); len(ids) != 0 {
		t.Fatalf("proposed lessons = %v", ids)
	}
	accepted := ideaJSONData(t, ideaCLIOK(t, "takeaway", "accept", first, "--config", f.cfg, "--reason", "confirmed", "--json"))
	if row := accepted["takeaway"].(map[string]any); row["status"] != "accepted" || row["reviewed"] != true || row["trust"] != "verified" ||
		accepted["previous"] != "proposed" {
		t.Fatalf("accept = %v", accepted)
	}
	if ids := lessons(); len(ids) != 1 || ids[0] != first {
		t.Fatalf("accepted lessons = %v", ids)
	}
	if out := ideaCLIOK(t, "takeaway", "retire", first, "--config", f.cfg); out != "takeaway "+first+": accepted -> retired\n" {
		t.Fatalf("retire = %q", out)
	}
	if ids := lessons(); len(ids) != 0 {
		t.Fatalf("retired lessons = %v", ids)
	}
	if out := ideaCLIOK(t, "takeaway", "reject", second, "--config", f.cfg, "--project", "alpha"); !strings.HasSuffix(out, "proposed -> rejected\n") {
		t.Fatalf("reject = %q", out)
	}
	if code, _, stderr := runForTest(t, "takeaway", "retire", second, "--config", f.cfg); code != 2 ||
		!strings.Contains(stderr, "invalid_transition: ") {
		t.Fatalf("retire rejected: exit %d (%s)", code, stderr)
	}
}

func TestTakeawayListFiltersAndPromote(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	first, second := submitTwo(t, f, alpha)

	// Act and assert
	if rows := takeawayRows(t, f, "--project", "alpha", "--polarity", " Positive "); len(rows) != 1 || rows[0]["id"] != second {
		t.Fatalf("positive = %v", rows)
	}
	if rows := takeawayRows(t, f, "--status", "ACCEPTED"); len(rows) != 0 {
		t.Fatalf("accepted = %v", rows)
	}
	if rows := takeawayRows(t, f, "--limit", "1"); len(rows) != 1 {
		t.Fatalf("limit = %v", rows)
	}
	if code, _, _ := runForTest(t, "takeaway", "promote", first, "--config", f.cfg); code != 2 {
		t.Fatalf("promote without --global: exit %d", code)
	}
	if code, _, stderr := runForTest(t, "takeaway", "promote", first, "--global", "--config", f.cfg); code != 2 ||
		!strings.Contains(stderr, "not_accepted") {
		t.Fatalf("promote proposed: exit %d (%s)", code, stderr)
	}
	ideaCLIOK(t, "takeaway", "accept", first, "--config", f.cfg)
	promoted := ideaJSONData(t, ideaCLIOK(t, "takeaway", "promote", first, "--global", "--config", f.cfg, "--json"))
	global := promoted["takeaway"].(map[string]any)
	if promoted["created"] != true || promoted["source_id"] != first || global["scope"] != "global" || global["project_id"] != "" {
		t.Fatalf("promote = %v", promoted)
	}
	if rows := takeawayRows(t, f, "--global"); len(rows) != 1 || rows[0]["id"] != global["id"] {
		t.Fatalf("global = %v", rows)
	}
	if rows := takeawayRows(t, f, "--project", "alpha", "--global"); len(rows) != 3 {
		t.Fatalf("alpha + global = %v", rows)
	}
	if out := ideaCLIOK(t, "takeaway", "list", "--config", f.cfg, "--global"); !strings.Contains(out, "[accepted] negative global") {
		t.Fatalf("list text = %s", out)
	}
	for _, args := range [][]string{{"--limit", "0"}, {"extra"}} {
		full := append([]string{"takeaway", "list", "--config", f.cfg}, args...)
		if code, _, _ := runForTest(t, full...); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
	if code, _, _ := runForTest(t, "takeaway", "show", "tk-2026-12-06-missing-01jdxk2m3n4p5q6r7s8t9v0w9z", "--config", f.cfg); code != 1 {
		t.Fatalf("show missing: exit %d", code)
	}
}

func TestReviewRendersTheTakeawayFindings(t *testing.T) {
	// Arrange: one proposed, one unhelpful (three down votes), one
	// contradiction, one unreadable file.
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	first, second := submitTwo(t, f, alpha)
	ideaCLIOK(t, "takeaway", "accept", second, "--config", f.cfg)
	for _, native := range []string{"native-down-1", "native-down-2", "native-down-3"} {
		voter := reflectSession(t, f, "claude", native)
		ideaCLIOK(t, "reflect", "feedback", second, "--unhelpful", "--config", f.cfg, "--project", "alpha",
			"--session", voter.ID, "--harness", "claude")
	}
	later := reflectSession(t, f, "claude", "native-contradiction")
	path := writeReflectFile(t, `{"takeaways":[`+reflectDraftJSON("positive", reflectContradictTrig, reflectContradictRecom, "")+`]}`)
	data := reflectSubmitJSON(t, f, path, "--session", later.ID, "--harness", "claude")
	if items := reflectItems(t, data); items[0]["contradicts"] != first {
		t.Fatalf("contradiction items = %v", items)
	}
	bad := filepath.Join(f.dataDir, "projects", "alpha", "takeaways", "tk-2026-12-06-broken-01jdxk2m3n4p5q6r7s8t9v0w8z.md")
	if err := os.WriteFile(bad, []byte("not a takeaway\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	out := ideaCLIOK(t, "review", "--config", f.cfg, "--project", "alpha")

	// Assert
	for _, kind := range []string{"takeaway-proposed", "takeaway-unhelpful", "takeaway-contradiction", "takeaway-unreadable"} {
		if !strings.Contains(out, kind) {
			t.Fatalf("review misses %s:\n%s", kind, out)
		}
	}
	if !strings.Contains(out, "brain takeaway accept|reject "+first) {
		t.Fatalf("review misses the person hint:\n%s", out)
	}
}

// The MCP tools against the real use cases: agent submit, and neither accept
// nor reject through brain_judge (a person reviews), stdout JSON-RPC only.
func TestMCPReflectAndJudgeAgainstTheRealStore(t *testing.T) {
	// Arrange
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	submit := `{"action":"submit","project":"alpha","session_id":"` + alpha.ID + `","harness":"claude","takeaways":[` +
		reflectDraftJSON("negative", reflectTriggerA, reflectRecommendA, "") + `,` +
		reflectDraftJSON("positive", reflectTriggerB, reflectRecommendB, "") + `]}`

	// Act
	code, responses, stderr := runMCPArgsForTest(t, []string{f.cfg, "--allow-write"},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		mcpToolCall(2, "brain_reflect", submit),
		mcpToolCall(3, "brain_reflect", `{"action":"list","project":"alpha"}`),
		mcpToolCall(4, "brain_reflect", `{"action":"submit","project":"alpha","session_id":"x","harness":"claude","origin":"human"}`),
	)
	if code != 0 || len(responses) != 4 {
		t.Fatalf("exit %d, %d responses: %s", code, len(responses), stderr)
	}
	items := mcpStructured(t, mcpResult(t, responses[1]))["items"].([]any)
	first := items[0].(map[string]any)["id"].(string)
	second := items[1].(map[string]any)["id"].(string)
	_, judged, stderr := runMCPArgsForTest(t, []string{f.cfg, "--allow-write"},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		mcpToolCall(2, "brain_judge", `{"action":"accept","id":"`+first+`","project":"alpha"}`),
		mcpToolCall(3, "brain_judge", `{"action":"reject","id":"`+second+`","project":"alpha"}`),
	)

	// Assert
	if rows, _ := mcpStructured(t, mcpResult(t, responses[2]))["takeaways"].([]any); len(rows) != 2 {
		t.Fatalf("list = %v", rows)
	}
	if refused := mcpResult(t, responses[3]); refused["isError"] != true {
		t.Fatalf("origin accepted: %v", refused)
	}
	if len(judged) != 3 {
		t.Fatalf("judge responses = %v (%s)", judged, stderr)
	}
	for index, id := range []string{first, second} {
		judgedResult := mcpResult(t, judged[index+1])
		refusal := mcpStructured(t, judgedResult)
		if judgedResult["isError"] != true || !strings.HasPrefix(refusal["message"].(string), "invalid_reviewer: ") ||
			refusal["try_instead"] != "a person reviews takeaways: ask the user to run brain takeaway accept|reject "+id {
			t.Fatalf("judge %s = %v", id, refusal)
		}
	}
	for _, row := range takeawayRows(t, f, "--project", "alpha") {
		if row["status"] != "proposed" || row["origin"] != "agent" || row["reviewed"] != false {
			t.Fatalf("an agent changed a takeaway: %v", row)
		}
	}
}
