package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func runAgentHookEventsForTest(t *testing.T, f agentHookFixture, check bool, events []string, hosts ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := syncAgentHooks(agentHookSyncOptions{
		home: f.home, exe: hookTestExe, cfg: hookTestCfg, dataDir: f.dataDir(),
		check: check, hosts: hosts, events: events,
	}, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// brainCommandsByEvent maps every hook event key of a JSON hook file to its
// brain commands.
func brainCommandsByEvent(t *testing.T, path, host string) map[string][]string {
	t.Helper()
	lines, err := agentHookCommandLinesInFile(path, host)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, line := range lines {
		event, command, _ := strings.Cut(line, "\x00")
		out[event] = append(out[event], command)
	}
	return out
}

func hookCommand(subcmd, host string) string {
	return `"C:/tools/brain/brain.exe" session ` + subcmd + ` --hook ` + host + ` --config C:/data/brain.yaml`
}

func statusFor(t *testing.T, f agentHookFixture, defaults []string) map[string]agentHookHostStatus {
	t.Helper()
	report := collectAgentHooksStatus(agentHookStatusOptions{
		home: f.home, exe: hookTestExe, cfg: hookTestCfg, dataDir: f.dataDir(), defaultEvents: defaults,
	})
	out := map[string]agentHookHostStatus{}
	for _, host := range report.Hosts {
		out[host.Host] = host
	}
	return out
}

func TestParseAgentHookEvents(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    []string
		wantErr string
	}{
		{name: "legacy footprint", in: "start,end", want: []string{"start", "end"}},
		{name: "trims, dedupes and orders", in: " tool , PROMPT,tool,start", want: []string{"start", "prompt", "tool"}},
		{name: "every event", in: "subagent_stop,tool,prompt,stop,compact,end,start", want: agentHookEventNames},
		{name: "unknown name", in: "start,commit", wantErr: `unknown hook event "commit"`},
		{name: "empty list", in: " , ", wantErr: "no hook events"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseAgentHookEvents(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestDefaultAgentHookEventsPerCaptureLevel(t *testing.T) {
	tests := []struct {
		level domain.CaptureLevel
		want  []string
	}{
		{domain.CaptureOff, []string{"start", "end"}},
		{domain.CaptureMetadata, agentHookEventNames},
		{domain.CapturePrompts, agentHookEventNames},
		{domain.CaptureExcerpt, agentHookEventNames},
		{domain.CaptureFull, agentHookEventNames},
	}
	for _, tt := range tests {
		if got := defaultAgentHookEvents(tt.level); !slices.Equal(got, tt.want) {
			t.Errorf("level %s: got %v, want %v", tt.level, got, tt.want)
		}
	}
}

func TestAgentHooksInstallEveryEventPerHost(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)

	code, stdout, stderr := runAgentHookEventsForTest(t, f, false, agentHookEventNames)
	if code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}

	claude := brainCommandsByEvent(t, f.claude, "claude")
	wantClaude := map[string]string{
		"SessionStart": "start", "SessionEnd": "end", "PreCompact": "event", "Stop": "event",
		"UserPromptSubmit": "event", "PostToolUse": "event", "PostToolUseFailure": "event", "SubagentStop": "event",
	}
	if len(claude) != len(wantClaude) {
		t.Errorf("claude events = %v", claude)
	}
	for event, subcmd := range wantClaude {
		if got := claude[event]; len(got) != 1 || got[0] != hookCommand(subcmd, "claude") {
			t.Errorf("claude %s = %q, want %q", event, got, hookCommand(subcmd, "claude"))
		}
	}

	codex := brainCommandsByEvent(t, f.codex, "codex")
	wantCodex := map[string]string{
		"SessionStart": "start", "Stop": "end", "SessionEnd": "end", "PreCompact": "event",
		"UserPromptSubmit": "event", "PostToolUse": "event", "SubagentStop": "event",
	}
	if len(codex) != len(wantCodex) {
		t.Errorf("codex events = %v", codex)
	}
	for event, subcmd := range wantCodex {
		if got := codex[event]; len(got) != 1 || got[0] != hookCommand(subcmd, "codex") {
			t.Errorf("codex %s = %q, want %q", event, got, hookCommand(subcmd, "codex"))
		}
	}

	plugin := agentsRead(t, filepath.Join(f.opencode, "plugins", "brain-handoff.js"))
	if !strings.Contains(plugin, `const BRAIN_HOOK_EVENTS = "start,end,compact,prompt,tool";`) {
		t.Error("plugin event list not rendered")
	}
	for _, want := range []string{
		"  claude events: install start,end,compact,stop,prompt,tool,subagent_stop\n",
		"  codex events: install start,end,compact,prompt,tool,subagent_stop; not supported by codex stop\n",
		"  opencode events: install start,end,compact,prompt,tool; not supported by opencode stop,subagent_stop\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, stdout)
		}
	}
}

func TestAgentHooksSubsetRemovesOnlyBrainHooks(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	agentsWrite(t, f.claude, `{"hooks":{"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"orca-lint"}]}]}}`)
	if code, _, stderr := runAgentHookEventsForTest(t, f, false, agentHookEventNames); code != 0 {
		t.Fatalf("full install exit = %d (stderr: %s)", code, stderr)
	}
	// A brain hook that shares a group with a foreign hook.
	raw := agentsRead(t, f.claude)
	shared := strings.Replace(raw, `"command": "orca-lint"`,
		`"command": "orca-lint"
          },
          {
            "type": "command",
            "command": "\"C:/old/brain.exe\" session event --hook claude --config C:/data/brain.yaml"`, 1)
	agentsWrite(t, f.claude, shared)

	code, stdout, stderr := runAgentHookEventsForTest(t, f, false, []string{"start", "end"})
	if code != 0 {
		t.Fatalf("subset exit = %d (stderr: %s)", code, stderr)
	}
	claude := brainCommandsByEvent(t, f.claude, "claude")
	if len(claude) != 2 || claude["SessionStart"] == nil || claude["SessionEnd"] == nil {
		t.Errorf("claude brain hooks after subset = %v", claude)
	}
	if got := agentHookCommands(t, f.claude, "PostToolUse"); len(got) != 1 || got[0] != "orca-lint" {
		t.Errorf("foreign PostToolUse hook = %q, want only orca-lint", got)
	}
	settings := agentsRead(t, f.claude)
	for _, gone := range []string{`"PreCompact"`, `"UserPromptSubmit"`, `"SubagentStop"`, `"PostToolUseFailure"`} {
		if strings.Contains(settings, gone) {
			t.Errorf("empty event %s left behind:\n%s", gone, settings)
		}
	}
	if !strings.Contains(settings, `"matcher": "Bash"`) {
		t.Error("the foreign group lost its matcher")
	}
	codex := brainCommandsByEvent(t, f.codex, "codex")
	if len(codex) != 3 || codex["Stop"] == nil || codex["SessionEnd"] == nil || codex["SessionStart"] == nil {
		t.Errorf("codex brain hooks after subset = %v", codex)
	}
	plugin := agentsRead(t, filepath.Join(f.opencode, "plugins", "brain-handoff.js"))
	if !strings.Contains(plugin, `const BRAIN_HOOK_EVENTS = "start,end";`) {
		t.Error("plugin event list not narrowed")
	}
	for _, want := range []string{
		"  claude events: present start,end; remove compact,stop,prompt,tool,subagent_stop\n",
		"  codex events: present start,end; remove compact,prompt,tool,subagent_stop\n",
		"  opencode events: present start,end; remove compact,prompt,tool\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, stdout)
		}
	}

	// Idempotent: a second run changes nothing and reports the events present.
	before := []string{agentsRead(t, f.claude), agentsRead(t, f.codex), plugin,
		agentsRead(t, agentHookTrustPath(f.dataDir()))}
	code, stdout, _ = runAgentHookEventsForTest(t, f, false, []string{"start", "end"})
	if code != 0 || strings.Contains(stdout, "updated") || strings.Count(stdout, "unchanged ") != 3 {
		t.Fatalf("second run exit = %d:\n%s", code, stdout)
	}
	if !strings.Contains(stdout, "  claude events: present start,end\n") {
		t.Errorf("second run must report present events:\n%s", stdout)
	}
	after := []string{agentsRead(t, f.claude), agentsRead(t, f.codex),
		agentsRead(t, filepath.Join(f.opencode, "plugins", "brain-handoff.js")),
		agentsRead(t, agentHookTrustPath(f.dataDir()))}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("file %d changed on an in-sync run", i)
		}
	}
}

func TestAgentHooksCheckReportsPendingRemoval(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	if code, _, stderr := runAgentHookEventsForTest(t, f, false, nil); code != 0 {
		t.Fatalf("install exit = %d (stderr: %s)", code, stderr)
	}
	before := agentsRead(t, f.claude)
	code, stdout, _ := runAgentHookEventsForTest(t, f, true, []string{"start", "end", "tool"}, "claude")
	if code != 1 {
		t.Fatalf("--check exit = %d, want 1", code)
	}
	if !strings.Contains(stdout, "would update "+f.claude+"\n") ||
		!strings.Contains(stdout, "  claude events: present start,end,tool; would remove compact,stop,prompt,subagent_stop\n") {
		t.Errorf("--check output:\n%s", stdout)
	}
	if agentsRead(t, f.claude) != before {
		t.Error("--check must not write")
	}
}

func TestAgentHooksSubsetKeepsBOMAndMalformedJSON(t *testing.T) {
	f := newAgentHookFixture(t)
	agentsWrite(t, f.claude, agentsUTF8BOM+`{"model":"opus"}`)
	if code, _, stderr := runAgentHookEventsForTest(t, f, false, nil, "claude"); code != 0 {
		t.Fatalf("install exit = %d (stderr: %s)", code, stderr)
	}
	if code, _, stderr := runAgentHookEventsForTest(t, f, false, []string{"start"}, "claude"); code != 0 {
		t.Fatalf("subset exit = %d (stderr: %s)", code, stderr)
	}
	got := agentsRead(t, f.claude)
	if !strings.HasPrefix(got, agentsUTF8BOM) || !strings.Contains(got, `"model": "opus"`) {
		t.Errorf("BOM or user key lost:\n%q", got)
	}
	if events := brainCommandsByEvent(t, f.claude, "claude"); len(events) != 1 || events["SessionStart"] == nil {
		t.Errorf("brain hooks = %v, want SessionStart only", events)
	}

	agentsWrite(t, f.claude, `{"hooks": {"Stop": [1,`)
	code, _, stderr := runAgentHookEventsForTest(t, f, false, []string{"start"}, "claude")
	if code != 1 || !strings.Contains(stderr, "parse JSON") {
		t.Fatalf("exit = %d, stderr = %q; want 1 with a parse error", code, stderr)
	}
	if agentsRead(t, f.claude) != `{"hooks": {"Stop": [1,` {
		t.Error("malformed settings.json must not be modified")
	}
}

func TestAgentHooksRecordEventSetInTrustState(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	if code, _, stderr := runAgentHookEventsForTest(t, f, false, []string{"start", "end", "stop"}); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	state := loadAgentHookTrust(f.dataDir())
	want := map[string][]string{
		"claude":   {"start", "end", "stop"},
		"codex":    {"start", "end"},
		"opencode": {"start", "end"},
	}
	for host, events := range want {
		if got := state.Hosts[host].Events; !slices.Equal(got, events) {
			t.Errorf("%s recorded events = %v, want %v", host, got, events)
		}
	}
	if state.Hosts["opencode"].Hash != "" || state.Hosts["codex"].Hash == "" {
		t.Errorf("hashes = %+v", state.Hosts)
	}
	raw := agentsRead(t, agentHookTrustPath(f.dataDir()))
	if strings.Contains(raw, hookTestExe) {
		t.Error("the trust state must not store the executable path")
	}
}

// writeLegacyInstall writes the hooks of a release before the session events
// and a trust state without an event set.
func writeLegacyInstall(t *testing.T, f agentHookFixture) {
	t.Helper()
	f.installAll(t)
	targets := agentHookTargetsFor(f.home, hookTestExe, hookTestCfg, agentHookLegacyEvents)
	for _, target := range targets[:2] {
		data, _, err := target.build(nil)
		if err != nil {
			t.Fatal(err)
		}
		agentsWrite(t, target.path, string(data))
	}
	agentsWrite(t, filepath.Join(f.opencode, "plugins", "brain-handoff.js"),
		"// brain plugin\nconst args = [\"session\", \"end\"];\n")
	state := map[string]any{"version": 1, "hosts": map[string]any{
		"codex":  map[string]string{"path": f.codex, "hash": agentHookTrustHash(targets[1], hookTestExe, hookTestCfg)},
		"claude": map[string]string{"path": f.claude, "hash": agentHookTrustHash(targets[0], hookTestExe, hookTestCfg)},
	}}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	agentsWrite(t, agentHookTrustPath(f.dataDir()), string(raw))
}

func TestHooksStatusReportsLegacyInstallAsOutdated(t *testing.T) {
	f := newAgentHookFixture(t)
	writeLegacyInstall(t, f)

	status := statusFor(t, f, agentHookEventNames)
	for _, host := range agentHookHosts {
		got := status[host]
		if !got.Installed || !got.Outdated || !strings.Contains(got.Detail, "predates the session hook events") ||
			!strings.Contains(got.Detail, "brain agents sync --hooks --host "+host) ||
			got.Refresh != "brain agents sync --hooks --host "+host {
			t.Errorf("%s status = %+v", host, got)
		}
		if !slices.Equal(got.Events, []string{"start", "end"}) {
			t.Errorf("%s installed events = %v", host, got.Events)
		}
	}

	// At capture level off the legacy footprint is exactly the default.
	for host, got := range statusFor(t, f, defaultAgentHookEvents(domain.CaptureOff)) {
		if got.Outdated || (host != "opencode" && got.Detail != "ok") {
			t.Errorf("%s at level off = %+v", host, got)
		}
	}

	checks := agentHooksDoctorResult(collectAgentHooksStatus(agentHookStatusOptions{
		home: f.home, exe: hookTestExe, cfg: hookTestCfg, dataDir: f.dataDir(), defaultEvents: agentHookEventNames,
	}))
	if len(checks) != 1 || checks[0].Status != "warn" || checks[0].Code != "agent-hooks-outdated" ||
		!strings.Contains(checks[0].Message, "claude: predates") {
		t.Errorf("doctor checks = %+v", checks)
	}
}

func TestHooksStatusAcceptsDeliberateSubset(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	if code, _, stderr := runAgentHookEventsForTest(t, f, false, []string{"start", "end"}); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	for host, got := range statusFor(t, f, agentHookEventNames) {
		if !got.Installed || got.Outdated || got.Detail != "ok" {
			t.Errorf("%s status = %+v, want ok for a recorded subset", host, got)
		}
	}
	checks := agentHooksDoctorResult(collectAgentHooksStatus(agentHookStatusOptions{
		home: f.home, exe: hookTestExe, cfg: hookTestCfg, dataDir: f.dataDir(), defaultEvents: agentHookEventNames,
	}))
	if len(checks) != 1 || checks[0].Status != "ok" {
		t.Errorf("doctor checks = %+v", checks)
	}

	// A recorded event whose hook was deleted by hand is incomplete, not outdated.
	settings := strings.Replace(agentsRead(t, f.claude), `"SessionEnd"`, `"SessionEndX"`, 1)
	agentsWrite(t, f.claude, settings)
	got := statusFor(t, f, agentHookEventNames)["claude"]
	if got.Outdated || got.Problem != "incomplete" || !strings.Contains(got.Detail, "incomplete (missing end)") {
		t.Errorf("claude status = %+v", got)
	}
}

func TestDoctorSkipsHostsWithoutBrainHooks(t *testing.T) {
	f := newAgentHookFixture(t)
	if checks := agentHooksDoctorResult(collectAgentHooksStatus(agentHookStatusOptions{
		home: f.home, exe: hookTestExe, cfg: hookTestCfg, dataDir: f.dataDir(),
	})); len(checks) != 0 {
		t.Errorf("doctor must not report agent hooks when none are installed: %+v", checks)
	}
	// A malformed foreign settings.json that brain never wrote is not a brain
	// hook problem either.
	agentsWrite(t, f.claude, `{"hooks": [`)
	if checks := agentHooksDoctorResult(collectAgentHooksStatus(agentHookStatusOptions{
		home: f.home, exe: hookTestExe, cfg: hookTestCfg, dataDir: f.dataDir(),
	})); len(checks) != 0 {
		t.Errorf("doctor must ignore an unreadable file brain never wrote: %+v", checks)
	}
}

func TestCodexTrustWarnsOnceWhenEventsGrow(t *testing.T) {
	f := newAgentHookFixture(t)
	writeLegacyInstall(t, f)

	code, stdout, stderr := runAgentHookEventsForTest(t, f, false, agentHookEventNames)
	if code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"brain hook events change to start,end,compact,prompt,tool,subagent_stop", "untrusted", "re-approve"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if !strings.Contains(stdout, "  codex events: install compact,prompt,tool,subagent_stop; present start,end") {
		t.Errorf("codex event report:\n%s", stdout)
	}
	if got := statusFor(t, f, agentHookEventNames)["codex"]; got.Outdated || got.Trust != "approved" {
		t.Errorf("codex after refresh = %+v", got)
	}

	_, _, stderr = runAgentHookEventsForTest(t, f, false, agentHookEventNames)
	if strings.Contains(stderr, "codex:") {
		t.Errorf("the trust warning must be printed once:\n%s", stderr)
	}
}

func TestAgentsSyncHooksEventsFlag(t *testing.T) {
	writeConfig := func(t *testing.T, level string) (string, string) {
		t.Helper()
		root := t.TempDir()
		dataDir := filepath.Join(root, "brain")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		home := filepath.Join(root, "home")
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		content := "mode: local\ndata_dir: " + filepath.ToSlash(dataDir) + "\n"
		if level != "" {
			content += "capture:\n  level: " + level + "\n"
		}
		cfg := filepath.Join(dataDir, "brain.yaml")
		agentsWrite(t, cfg, content)
		return cfg, home
	}
	tests := []struct {
		name      string
		level     string
		args      []string
		wantCode  int
		wantTool  bool
		wantStart bool
	}{
		{name: "default metadata installs every event", args: []string{"--hooks"}, wantTool: true, wantStart: true},
		{name: "level off installs start and end", level: "off", args: []string{"--hooks"}, wantStart: true},
		{name: "explicit list implies --hooks", level: "off", args: []string{"--hooks-events", "tool"}, wantTool: true},
		{name: "unknown event is a usage error", args: []string{"--hooks-events", "start,commit"}, wantCode: 2},
		{name: "explicit empty list is a usage error", args: []string{"--hooks-events="}, wantCode: 2},
		{name: "blank list is a usage error", args: []string{"--hooks-events", " "}, wantCode: 2},
		{name: "default keyword installs the capture default", level: "off", args: []string{"--hooks-events", "default"}, wantStart: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, home := writeConfig(t, tt.level)
			args := append([]string{"agents", "sync", "--host", "claude", "--home", home, "--config", cfg}, tt.args...)
			code, stdout, stderr := runForTest(t, args...)
			if code != tt.wantCode {
				t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, tt.wantCode, stdout, stderr)
			}
			if tt.wantCode != 0 {
				if !strings.Contains(stderr, "--hooks-events") {
					t.Errorf("usage error must name the flag: %s", stderr)
				}
				return
			}
			events := brainCommandsByEvent(t, filepath.Join(home, ".claude", "settings.json"), "claude")
			if (events["PostToolUse"] != nil) != tt.wantTool || (events["SessionStart"] != nil) != tt.wantStart {
				t.Errorf("installed = %v", events)
			}
		})
	}
}
