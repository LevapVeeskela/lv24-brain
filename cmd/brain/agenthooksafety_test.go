package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// syncHookOptionsForTest runs syncAgentHooks with explicit options.
func syncHookOptionsForTest(t *testing.T, opts agentHookSyncOptions) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := syncAgentHooks(opts, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func fixtureSyncOptions(f agentHookFixture) agentHookSyncOptions {
	return agentHookSyncOptions{home: f.home, exe: hookTestExe, cfg: hookTestCfg, dataDir: f.dataDir()}
}

// brainHookTimeouts maps every hook event key of a JSON hook file to the
// timeouts of its brain hooks.
func brainHookTimeouts(t *testing.T, path, host string) map[string][]int {
	t.Helper()
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(agentsRead(t, path)), &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string][]int{}
	for event, groups := range doc.Hooks {
		for _, group := range groups {
			for _, hook := range group.Hooks {
				if isBrainHostCommand(hook.Command, host) {
					out[event] = append(out[event], hook.Timeout)
				}
			}
		}
	}
	return out
}

// Review item 2: a plain --hooks sync keeps a subset chosen with
// --hooks-events; --hooks-events default returns to the capture default.
func TestAgentHooksPlainSyncKeepsRecordedSubset(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	opts := fixtureSyncOptions(f)
	opts.events = []string{"start", "end"}
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("subset exit = %d (stderr: %s)", code, stderr)
	}
	before := agentsRead(t, f.claude)
	if !loadAgentHookTrust(f.dataDir()).Hosts["claude"].Explicit {
		t.Fatal("a --hooks-events set must be recorded as explicit")
	}

	plain := fixtureSyncOptions(f)
	plain.defaultEvents = agentHookEventNames
	code, stdout, stderr := syncHookOptionsForTest(t, plain)
	if code != 0 {
		t.Fatalf("plain exit = %d (stderr: %s)", code, stderr)
	}
	if agentsRead(t, f.claude) != before {
		t.Error("a plain --hooks sync must keep the recorded subset")
	}
	for _, host := range agentHookHosts {
		want := "  " + host + " events: kept the set chosen earlier with --hooks-events; " +
			"pass --hooks-events default to return to the capture.level default\n"
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, stdout)
		}
	}
	// The refresh command status prints is the same plain sync: safe.
	if got := agentHookRefreshCommand("claude"); got != "brain agents sync --hooks --host claude" {
		t.Errorf("refresh command = %q", got)
	}

	reset := fixtureSyncOptions(f)
	reset.defaultEvents, reset.resetEvents = agentHookEventNames, true
	if code, _, stderr := syncHookOptionsForTest(t, reset); code != 0 {
		t.Fatalf("reset exit = %d (stderr: %s)", code, stderr)
	}
	if events := brainCommandsByEvent(t, f.claude, "claude"); events["PostToolUse"] == nil {
		t.Errorf("--hooks-events default must install the capture default: %v", events)
	}
	if rec := loadAgentHookTrust(f.dataDir()).Hosts["claude"]; rec.Explicit || len(rec.Events) != len(agentHookEventNames) {
		t.Errorf("record after reset = %+v", rec)
	}
	_, stdout, _ = syncHookOptionsForTest(t, plain)
	if strings.Contains(stdout, "kept the set") {
		t.Errorf("a default set is not reported as kept:\n%s", stdout)
	}
}

// A set recorded by a default sync follows a later change of the default.
func TestAgentHooksDefaultRecordFollowsCaptureLevel(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	opts := fixtureSyncOptions(f)
	opts.defaultEvents = defaultAgentHookEvents(domain.CaptureOff)
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	opts.defaultEvents = defaultAgentHookEvents(domain.CaptureMetadata)
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	if events := brainCommandsByEvent(t, f.claude, "claude"); events["UserPromptSubmit"] == nil {
		t.Errorf("the new default must be installed: %v", events)
	}
}

// Review item 3: a plugin copied with an unreplaced __BRAIN_HOOK_EVENTS__
// enables every event and is neither outdated nor stale.
func TestHooksStatusReadsUnreplacedOpenCodePlaceholder(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	rendered := string(openCodePluginRendered(hookTestExe, hookTestCfg, openCodeHookEvents))
	full := `const BRAIN_HOOK_EVENTS = "start,end,compact,prompt,tool";`
	if !strings.Contains(rendered, full) {
		t.Fatal("rendered plugin has no full event list")
	}
	plugin := strings.Replace(rendered, full, string(openCodeEventsPlaceholderLine), 1)
	agentsWrite(t, filepath.Join(f.opencode, "plugins", "brain-handoff.js"), plugin)

	if got := openCodePluginEvents([]byte(plugin)); !slices.Equal(got, openCodeHookEvents) {
		t.Errorf("events = %v, want every OpenCode event", got)
	}
	got := statusFor(t, f, agentHookEventNames)["opencode"]
	if !got.Installed || got.Outdated || got.Problem != "" || got.Detail != "ok" ||
		!slices.Equal(got.Events, openCodeHookEvents) {
		t.Errorf("opencode status = %+v", got)
	}
}

// Review item 4: only the brain binary followed by the exact marker is a
// brain hook.
func TestBrainHookCommandRecognition(t *testing.T) {
	event := agentHookSpec{event: "UserPromptSubmit", subcmd: "event", agent: "claude", internal: hookEventPrompt}
	start := agentHookSpec{event: "SessionStart", subcmd: "start", agent: "claude", internal: hookEventStart}
	tests := []struct {
		name    string
		command string
		spec    agentHookSpec
		want    bool
	}{
		{"current install", hookCommand("event", "claude"), event, true},
		{"earlier install, other paths", `"C:/old/brain.exe" session start --hook claude --config C:/old/brain.yaml`, start, true},
		{"earlier install, unquoted on PATH", `brain session start --hook claude`, start, true},
		{"unix path", `/usr/local/bin/brain session event --hook claude --config /etc/brain.yaml`, event, true},
		{"single-quoted path with spaces", `'C:\Program Files\brain\brain.exe' session event --hook claude`, event, true},
		{"spaces in exe and config", `"C:/Program Files/brain/brain.exe" session event --hook claude --config "C:/my data/brain.yaml"`, event, true},
		{"upper-case exe", `"C:/BIN/BRAIN.EXE" session event --hook claude`, event, true},
		{"chained wrapper", `foo && brain session event --hook claude-wrapper`, event, false},
		{"chained brain", `foo && brain session event --hook claude`, event, false},
		{"script with the marker", `log.sh session start --hook claude`, start, false},
		{"longer host name", `brain session event --hook claude-wrapper`, event, false},
		{"other binary", `"C:/x/brainy.exe" session event --hook claude`, event, false},
		{"unterminated quote", `"C:/x/brain.exe session event --hook claude`, event, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isBrainHookCommand(tt.command, tt.spec); got != tt.want {
				t.Errorf("isBrainHookCommand(%q) = %v, want %v", tt.command, got, tt.want)
			}
		})
	}
}

// Review item 4: foreign look-alike hooks survive install and removal, and
// hooks written by earlier releases are still rewritten in place.
func TestAgentHooksKeepLookAlikeHooksAndAdoptOldOnes(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	agentsWrite(t, f.claude, `{"hooks":{
  "UserPromptSubmit":[{"hooks":[{"type":"command","command":"foo && brain session event --hook claude-wrapper"}]}],
  "SessionStart":[{"hooks":[
    {"type":"command","command":"log.sh session start --hook claude"},
    {"type":"command","command":"\"C:/old/brain.exe\" session start --hook claude --config C:/old/brain.yaml","timeout":10}
  ]}],
  "SessionEnd":[{"hooks":[{"type":"command","command":"brain session end --hook claude","timeout":10}]}]
}}`)

	for _, events := range [][]string{agentHookEventNames, {"start", "end"}, {"end"}} {
		opts := fixtureSyncOptions(f)
		opts.events, opts.hosts = events, []string{"claude"}
		if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
			t.Fatalf("%v: exit = %d (stderr: %s)", events, code, stderr)
		}
		if got := agentHookCommands(t, f.claude, "UserPromptSubmit"); !slices.Contains(got, "foo && brain session event --hook claude-wrapper") {
			t.Errorf("%v: chained wrapper hook lost: %q", events, got)
		}
		if got := agentHookCommands(t, f.claude, "SessionStart"); !slices.Contains(got, "log.sh session start --hook claude") {
			t.Errorf("%v: script hook lost: %q", events, got)
		}
		if got := agentHookCommands(t, f.claude, "SessionEnd"); len(got) != 1 || got[0] != hookCommand("end", "claude") {
			t.Errorf("%v: the earlier brain end hook must be rewritten in place: %q", events, got)
		}
	}
	// After {"end"} the old brain start hook is gone, the script stays alone.
	if got := agentHookCommands(t, f.claude, "SessionStart"); len(got) != 1 {
		t.Errorf("SessionStart after removing start = %q", got)
	}
}

// Review item 6: fast-path events get 3 s, the others 10 s; an old timeout
// is updated once.
func TestAgentHooksFastPathTimeouts(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	opts := fixtureSyncOptions(f)
	opts.events = agentHookEventNames
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	fast := map[string]bool{"UserPromptSubmit": true, "PostToolUse": true, "PostToolUseFailure": true, "SubagentStop": true}
	for host, path := range map[string]string{"claude": f.claude, "codex": f.codex} {
		timeouts := brainHookTimeouts(t, path, host)
		if len(timeouts) == 0 {
			t.Fatalf("%s: no brain hooks", host)
		}
		for event, got := range timeouts {
			want := 10
			if fast[event] {
				want = 3
			}
			if len(got) != 1 || got[0] != want {
				t.Errorf("%s %s timeout = %v, want %d", host, event, got, want)
			}
		}
	}

	// A file from the first 0.30 build: every brain hook at 10 s.
	agentsWrite(t, f.claude, strings.ReplaceAll(agentsRead(t, f.claude), `"timeout": 3`, `"timeout": 10`))
	opts.hosts = []string{"claude"}
	_, stdout, _ := syncHookOptionsForTest(t, opts)
	if !strings.Contains(stdout, "updated "+f.claude+"\n") {
		t.Errorf("an old timeout must count as a change:\n%s", stdout)
	}
	if got := brainHookTimeouts(t, f.claude, "claude")["PostToolUse"]; len(got) != 1 || got[0] != 3 {
		t.Errorf("PostToolUse timeout after refresh = %v", got)
	}
	_, stdout, _ = syncHookOptionsForTest(t, opts)
	if !strings.Contains(stdout, "unchanged "+f.claude+"\n") {
		t.Errorf("the timeout update must happen exactly once:\n%s", stdout)
	}
}

// Review item 7: a recorded subset smaller than the capture default gets an
// informational note, never a problem.
func TestHooksStatusNotesEventsNotCaptured(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	opts := fixtureSyncOptions(f)
	opts.events = []string{"start", "end", "tool"}
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	status := statusFor(t, f, agentHookEventNames)
	want := map[string]string{
		"claude":   "not captured: compact,stop,prompt,subagent_stop",
		"codex":    "not captured: compact,prompt,subagent_stop",
		"opencode": "not captured: compact,prompt",
	}
	for host, note := range want {
		got := status[host]
		if got.Detail != "ok" || got.Problem != "" || got.Outdated || !strings.HasPrefix(got.Note, note+" (") ||
			!strings.Contains(got.Note, "--hooks-events default --host "+host) {
			t.Errorf("%s status = %+v", host, got)
		}
	}
	var text bytes.Buffer
	if code := runAgentHooksStatus(agentHookStatusOptions{home: f.home, exe: hookTestExe, cfg: hookTestCfg,
		dataDir: f.dataDir(), defaultEvents: agentHookEventNames}, &text, &bytes.Buffer{}); code != 0 {
		t.Fatalf("status exit = %d", code)
	}
	if !strings.Contains(text.String(), "note: not captured: compact,stop,prompt,subagent_stop") {
		t.Errorf("text status must show the note:\n%s", text.String())
	}
	checks := agentHooksDoctorResult(collectAgentHooksStatus(agentHookStatusOptions{home: f.home, exe: hookTestExe,
		cfg: hookTestCfg, dataDir: f.dataDir(), defaultEvents: agentHookEventNames}))
	if len(checks) != 1 || checks[0].Status != "ok" {
		t.Errorf("a note is not a doctor warning: %+v", checks)
	}
	// At level off the subset covers the default: no note.
	if got := statusFor(t, f, defaultAgentHookEvents(domain.CaptureOff))["claude"]; got.Note != "" {
		t.Errorf("note at level off = %q", got.Note)
	}
}

// Review items 8 and 15: the doctor check needs a local data directory and a
// home directory, and runDoctor takes the home from the injectable resolver.
func TestAgentHooksDoctorChecksModes(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	if code, _, stderr := syncHookOptionsForTest(t, fixtureSyncOptions(f)); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	local := config.BrainConfig{Mode: "local", DataDir: f.dataDir()}
	tests := []struct {
		name string
		cfg  config.BrainConfig
		home string
	}{
		{"server mode", config.BrainConfig{Mode: config.ModeServer, DataDir: f.dataDir()}, f.home},
		{"no data dir", config.BrainConfig{Mode: "local"}, f.home},
		{"no home", local, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if checks := agentHooksDoctorChecks(hookTestCfg, tt.cfg, tt.home); checks != nil {
				t.Errorf("checks = %+v, want none", checks)
			}
		})
	}
	// With a home the stale commands (this test binary is not hookTestExe)
	// are reported under their own code.
	checks := agentHooksDoctorChecks(hookTestCfg, local, f.home)
	if len(checks) != 1 || checks[0].Code != "agent-hooks-stale" {
		t.Errorf("checks = %+v", checks)
	}
}

func TestDoctorReadsAgentHooksFromInjectedHome(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfgPath := filepath.Join(dataDir, "brain.yaml")
	agentsWrite(t, cfgPath, "mode: local\ndata_dir: "+filepath.ToSlash(dataDir)+"\n")
	home := filepath.Join(root, "home")
	f := agentHookFixture{home: home, claude: filepath.Join(home, ".claude", "settings.json")}
	agentsWrite(t, f.claude, `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"brain session start --hook claude"}]}]}}`)

	previous := agentHooksHomeDir
	t.Cleanup(func() { agentHooksHomeDir = previous })
	doctorCodes := func() []string {
		t.Helper()
		_, stdout, _ := runForTest(t, "doctor", "--json", "--config", cfgPath)
		var doc struct {
			Data struct {
				Checks []jsonDoctorCheck `json:"checks"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatalf("doctor JSON: %v\n%s", err, stdout)
		}
		var codes []string
		for _, check := range doc.Data.Checks {
			if check.Name == "agent hooks" {
				codes = append(codes, check.Status+":"+check.Code)
			}
		}
		return codes
	}
	agentHooksHomeDir = func() (string, error) { return home, nil }
	if got := doctorCodes(); !slices.Equal(got, []string{"warn:agent-hooks-stale"}) {
		t.Errorf("doctor with the injected home = %v", got)
	}
	agentHooksHomeDir = func() (string, error) { return "", os.ErrNotExist }
	if got := doctorCodes(); len(got) != 0 {
		t.Errorf("doctor without a home = %v, want no agent hooks check", got)
	}
}

// Review items 9 and 10: separate doctor codes, and an unreadable file is
// reported by base name and error kind only.
func TestAgentHooksDoctorCodesAndUnreadableDetail(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	if code, _, stderr := syncHookOptionsForTest(t, fixtureSyncOptions(f)); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	agentsWrite(t, f.claude, `{"hooks": [`)
	report := collectAgentHooksStatus(agentHookStatusOptions{home: f.home, exe: "C:/new/brain.exe", cfg: hookTestCfg,
		dataDir: f.dataDir(), defaultEvents: agentHookEventNames})
	hosts := map[string]agentHookHostStatus{}
	for _, host := range report.Hosts {
		hosts[host.Host] = host
	}
	if got := hosts["claude"]; got.Detail != "unreadable: settings.json (invalid JSON)" || got.Problem != "unreadable" ||
		got.Refresh != "" {
		t.Errorf("claude = %+v", got)
	}
	if got := hosts["codex"]; got.Problem != "stale" || got.Refresh != "brain agents sync --hooks --host codex" {
		t.Errorf("codex = %+v", got)
	}
	checks := agentHooksDoctorResult(report)
	var codes []string
	for _, check := range checks {
		codes = append(codes, check.Code)
		if strings.Contains(check.Message, f.home) || strings.Contains(check.Message, filepath.ToSlash(f.home)) {
			t.Errorf("doctor message leaks the home path: %s", check.Message)
		}
	}
	if !slices.Equal(codes, []string{"agent-hooks-stale", "agent-hooks-unreadable"}) {
		t.Errorf("codes = %v", codes)
	}

	var text bytes.Buffer
	writeAgentHooksStatusText(&text, report)
	line := ""
	for _, l := range strings.Split(text.String(), "\n") {
		if strings.HasPrefix(l, "claude") {
			line = l
		}
	}
	detail, _, _ := strings.Cut(line, "  "+f.claude)
	if !strings.Contains(detail, "unreadable: settings.json (invalid JSON)") || strings.Contains(detail, f.home) {
		t.Errorf("status line = %q", line)
	}

	if kind := hookFileErrorKind(os.ErrPermission); kind != "permission denied" {
		t.Errorf("kind = %q", kind)
	}
}

// Review item 15: a run that only removes hooks still writes the one-time
// backup first.
func TestAgentHooksRemovalOnlyRunWritesBackup(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	targets := agentHookTargetsFor(f.home, hookTestExe, hookTestCfg, agentHookEventNames)
	data, _, err := targets[0].build(nil)
	if err != nil {
		t.Fatal(err)
	}
	agentsWrite(t, f.claude, string(data))

	opts := fixtureSyncOptions(f)
	opts.events, opts.hosts = []string{"start", "end"}, []string{"claude"}
	code, stdout, stderr := syncHookOptionsForTest(t, opts)
	if code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "  claude events: present start,end; remove compact,stop,prompt,tool,subagent_stop\n") {
		t.Fatalf("expected a removal-only run:\n%s", stdout)
	}
	if got := agentsRead(t, f.claude+agentHookBackupSuffix); got != string(data) {
		t.Error("the backup must hold the file before the removal")
	}
}

// Review item 15: a hook command with spaces in the binary and config paths
// is quoted, recognised and reported as ok.
func TestAgentHooksCommandWithSpacesInPaths(t *testing.T) {
	const exe, cfg = "C:/Program Files/brain/brain.exe", "C:/my data/brain.yaml"
	spec := agentHookSpec{event: "PostToolUse", subcmd: "event", agent: "claude", internal: hookEventTool}
	want := `"C:/Program Files/brain/brain.exe" session event --hook claude --config "C:/my data/brain.yaml"`
	if got := brainHookCommand(exe, cfg, spec); got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
	f := newAgentHookFixture(t)
	f.installAll(t)
	opts := agentHookSyncOptions{home: f.home, exe: exe, cfg: cfg, dataDir: f.dataDir(), hosts: []string{"claude"}}
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	if got := agentHookCommands(t, f.claude, "PostToolUse"); len(got) != 1 || got[0] != want {
		t.Errorf("PostToolUse = %q", got)
	}
	report := collectAgentHooksStatus(agentHookStatusOptions{home: f.home, exe: exe, cfg: cfg, dataDir: f.dataDir(),
		defaultEvents: agentHookEventNames})
	if got := report.Hosts[0]; got.Host != "claude" || got.Detail != "ok" {
		t.Errorf("claude status = %+v", got)
	}
	_, stdout, _ := syncHookOptionsForTest(t, opts)
	if !strings.Contains(stdout, "unchanged "+f.claude+"\n") {
		t.Errorf("a second run must find the quoted commands in place:\n%s", stdout)
	}
}

// Review item 15: selecting only an event Codex lacks removes every brain
// Codex hook and records an empty set.
func TestAgentHooksCodexWithNoneOfItsEvents(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	agentsWrite(t, f.codex, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"orca-stop"}]}]}}`)
	opts := fixtureSyncOptions(f)
	opts.events = agentHookEventNames
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}

	opts.events, opts.hosts = []string{"stop"}, []string{"codex"}
	code, stdout, stderr := syncHookOptionsForTest(t, opts)
	if code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	if want := "  codex events: remove start,end,compact,prompt,tool,subagent_stop; not supported by codex stop\n"; !strings.Contains(stdout, want) {
		t.Errorf("stdout missing %q:\n%s", want, stdout)
	}
	if got := brainCommandsByEvent(t, f.codex, "codex"); len(got) != 0 {
		t.Errorf("brain codex hooks left: %v", got)
	}
	if got := agentHookCommands(t, f.codex, "Stop"); len(got) != 1 || got[0] != "orca-stop" {
		t.Errorf("foreign Stop hook = %q", got)
	}
	rec := loadAgentHookTrust(f.dataDir()).Hosts["codex"]
	if rec.Events == nil || len(rec.Events) != 0 || rec.Hash != "" || !rec.Explicit {
		t.Errorf("codex record = %+v, want an explicit empty set", rec)
	}
	if got := statusFor(t, f, agentHookEventNames)["codex"]; got.Installed || got.Problem != "" {
		t.Errorf("codex status = %+v", got)
	}
}
