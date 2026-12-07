package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/config"
)

// Change A: release assets, the Desktop sidecar and the running executable
// are recognised as brain; look-alike scripts are not.
func TestBrainBinaryNameRecognition(t *testing.T) {
	event := agentHookSpec{event: "UserPromptSubmit", subcmd: "event", agent: "claude", internal: hookEventPrompt}
	start := agentHookSpec{event: "SessionStart", subcmd: "start", agent: "claude", internal: hookEventStart}
	tests := []struct {
		command string
		spec    agentHookSpec
		want    bool
	}{
		{`"C:/dl/brain_0.30.0_windows_amd64.exe" session event --hook claude --config C:/data/brain.yaml`, event, true},
		{`/opt/brain_0.30.0_linux_arm64 session start --hook claude`, start, true},
		{`"C:/Program Files/LV24 Brain/brain-x86_64-pc-windows-msvc.exe" session event --hook claude`, event, true},
		{`/Applications/LV24 Brain.app/Contents/MacOS/brain session start --hook claude`, start, false}, // unquoted path with a space: first token is "/Applications/LV24"
		{`"/Applications/LV24 Brain.app/Contents/MacOS/brain" session start --hook claude`, start, true},
		{`"C:/x/BRAIN-aarch64-apple-darwin" session start --hook claude`, start, true},
		{`"C:/tmp/` + runningBinaryName + `" session start --hook claude`, start, true},
		{`brainstorm.sh session start --hook claude`, start, false},
		{`log.sh session start --hook claude`, start, false},
		{`foo && brain session event --hook claude-wrapper`, event, false},
		{`brainy session start --hook claude`, start, false},
	}
	for _, tt := range tests {
		if got := isBrainHookCommand(tt.command, tt.spec); got != tt.want {
			t.Errorf("isBrainHookCommand(%q) = %v, want %v", tt.command, got, tt.want)
		}
	}
	if runningBinaryName == "" {
		t.Error("the running executable name must be known")
	}
}

// Change A: hooks written by a release asset or the Desktop sidecar are
// updated in place and removed, never duplicated.
func TestAgentHooksFromReleaseAndSidecarNamesAreAdopted(t *testing.T) {
	for _, exe := range []string{
		"C:/dl/brain_0.30.0_windows_amd64.exe",
		"C:/Program Files/LV24 Brain/brain-x86_64-pc-windows-msvc.exe",
	} {
		t.Run(filepath.Base(exe), func(t *testing.T) {
			f := newAgentHookFixture(t)
			f.installAll(t)
			agentsWrite(t, f.claude, `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"brainstorm.sh session start --hook claude"}]}]}}`)
			opts := agentHookSyncOptions{home: f.home, exe: exe, cfg: hookTestCfg, dataDir: f.dataDir(),
				hosts: []string{"claude"}, events: agentHookEventNames}
			for i := 0; i < 2; i++ {
				if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
					t.Fatalf("sync %d exit = %d (stderr: %s)", i, code, stderr)
				}
			}
			if got := agentHookCommands(t, f.claude, "PostToolUse"); len(got) != 1 {
				t.Fatalf("PostToolUse after two syncs = %q, want one entry", got)
			}

			opts.exe = hookTestExe
			if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
				t.Fatalf("exit = %d (stderr: %s)", code, stderr)
			}
			if got := agentHookCommands(t, f.claude, "PostToolUse"); len(got) != 1 || got[0] != hookCommand("event", "claude") {
				t.Errorf("PostToolUse after the binary moved = %q, want one rewritten entry", got)
			}
			if got := agentHookCommands(t, f.claude, "SessionStart"); len(got) != 2 ||
				!slices.Contains(got, "brainstorm.sh session start --hook claude") {
				t.Errorf("SessionStart = %q, want the script plus one brain hook", got)
			}

			opts.exe, opts.events = exe, []string{"end"}
			if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
				t.Fatalf("exit = %d (stderr: %s)", code, stderr)
			}
			if got := agentHookCommands(t, f.claude, "SessionStart"); len(got) != 1 || got[0] != "brainstorm.sh session start --hook claude" {
				t.Errorf("SessionStart after removal = %q, want the script only", got)
			}
			if got := brainCommandsByEvent(t, f.claude, "claude"); len(got) != 1 || got["SessionEnd"] == nil {
				t.Errorf("brain hooks after removal = %v", got)
			}
		})
	}
}

// rollbackFixture installs every event (an explicit set) next to foreign
// hooks and returns a fake previous binary that is not a Go executable.
func rollbackFixture(t *testing.T) (agentHookFixture, agentHookRollbackOptions) {
	t.Helper()
	f := newAgentHookFixture(t)
	f.installAll(t)
	agentsWrite(t, f.claude, `{"model":"opus","hooks":{"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"orca-lint"}]}]}}`)
	agentsWrite(t, f.codex, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"orca-stop"}]}]}}`)
	opts := fixtureSyncOptions(f)
	opts.events = agentHookEventNames
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("install exit = %d (stderr: %s)", code, stderr)
	}
	previous := filepath.Join(filepath.Dir(f.home), "brain.exe.previous")
	agentsWrite(t, previous, "not a go binary")
	return f, agentHookRollbackOptions{home: f.home, dataDir: f.dataDir(), previous: previous}
}

func TestRollbackReducesAgentHooksToStartEnd(t *testing.T) {
	f, opts := rollbackFixture(t)
	backups := map[string]string{
		f.claude: agentsRead(t, f.claude+agentHookBackupSuffix),
		f.codex:  agentsRead(t, f.codex+agentHookBackupSuffix),
	}
	plugin := filepath.Join(f.opencode, "plugins", "brain-handoff.js")

	var stdout, stderr bytes.Buffer
	reduceAgentHooksForRollback(opts, &stdout, &stderr)
	if stderr.Len() != 0 {
		t.Errorf("stderr = %s", stderr.String())
	}

	if got := brainCommandsByEvent(t, f.claude, "claude"); len(got) != 2 ||
		got["SessionStart"][0] != hookCommand("start", "claude") || got["SessionEnd"][0] != hookCommand("end", "claude") {
		t.Errorf("claude brain hooks = %v", got)
	}
	if got := agentHookCommands(t, f.claude, "PostToolUse"); len(got) != 1 || got[0] != "orca-lint" {
		t.Errorf("foreign claude hook = %q", got)
	}
	if !strings.Contains(agentsRead(t, f.claude), `"model": "opus"`) {
		t.Error("user settings lost")
	}
	codex := brainCommandsByEvent(t, f.codex, "codex")
	if len(codex) != 3 || codex["SessionStart"] == nil || codex["SessionEnd"] == nil || len(codex["Stop"]) != 1 {
		t.Errorf("codex brain hooks = %v", codex)
	}
	if got := agentHookCommands(t, f.codex, "Stop"); !slices.Contains(got, "orca-stop") {
		t.Errorf("foreign codex hook = %q", got)
	}
	text := agentsRead(t, plugin)
	if !strings.Contains(text, `const BRAIN_HOOK_EVENTS = "start,end";`) || !strings.Contains(text, "C:/tools/brain/brain.exe") {
		t.Error("plugin must keep its binary and send start and end only")
	}
	for path, want := range backups {
		if got := agentsRead(t, path+agentHookBackupSuffix); got != want {
			t.Errorf("backup of %s changed", filepath.Base(path))
		}
	}
	state := loadAgentHookTrust(f.dataDir())
	for _, host := range agentHookHosts {
		rec := state.Hosts[host]
		if rec.Explicit || !slices.Equal(rec.Events, []string{"start", "end"}) {
			t.Errorf("%s record = %+v, want a non-explicit start,end", host, rec)
		}
		want := "agent hooks: " + host + " reduced to start,end for the previous binary; after updating again restore them with: brain agents sync --hooks --host " + host + "\n"
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout missing %q:\n%s", want, stdout.String())
		}
	}
	if got := statusFor(t, f, agentHookEventNames)["codex"]; got.Trust != "approved" || got.Detail != "ok" {
		t.Errorf("codex status after rollback = %+v", got)
	}

	// After updating again a plain sync restores the capture default.
	plain := fixtureSyncOptions(f)
	plain.defaultEvents = agentHookEventNames
	if code, out, errOut := syncHookOptionsForTest(t, plain); code != 0 || strings.Contains(out, "kept the set") {
		t.Fatalf("plain sync exit = %d:\n%s%s", code, out, errOut)
	}
	if got := brainCommandsByEvent(t, f.claude, "claude"); got["UserPromptSubmit"] == nil {
		t.Errorf("plain sync must restore every event: %v", got)
	}

	// A second rollback finds nothing to do.
	stdout.Reset()
	before := agentsRead(t, f.claude)
	reduceAgentHooksForRollback(opts, &stdout, &stderr)
	reduceAgentHooksForRollback(opts, &stdout, &stderr)
	if agentsRead(t, f.claude) == before {
		t.Error("the restored events must be reduced again")
	}
	if strings.Count(stdout.String(), "agent hooks: claude") != 1 {
		t.Errorf("the second pass must change nothing:\n%s", stdout.String())
	}
}

func TestRollbackWithoutSessionEventHooksChangesNothing(t *testing.T) {
	f := newAgentHookFixture(t)
	f.installAll(t)
	agentsWrite(t, f.claude, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"log.sh session event --hook claude"}]}]}}`)
	// A legacy start/end install of Codex and OpenCode.
	opts := fixtureSyncOptions(f)
	opts.events, opts.hosts = []string{"start", "end"}, []string{"codex", "opencode"}
	if code, _, stderr := syncHookOptionsForTest(t, opts); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr)
	}
	plugin := filepath.Join(f.opencode, "plugins", "brain-handoff.js")
	before := []string{agentsRead(t, f.claude), agentsRead(t, f.codex), agentsRead(t, plugin),
		agentsRead(t, agentHookTrustPath(f.dataDir()))}

	var stdout, stderr bytes.Buffer
	reduceAgentHooksForRollback(agentHookRollbackOptions{home: f.home, dataDir: f.dataDir(),
		previous: filepath.Join(f.home, "missing.previous")}, &stdout, &stderr)
	after := []string{agentsRead(t, f.claude), agentsRead(t, f.codex), agentsRead(t, plugin),
		agentsRead(t, agentHookTrustPath(f.dataDir()))}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("file %d changed", i)
		}
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("output = %q / %q, want none", stdout.String(), stderr.String())
	}
	if _, err := os.Stat(f.claude + agentHookBackupSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Error("no backup may be written when nothing changes")
	}
}

func TestRollbackRewriteFailureDoesNotStopTheRollback(t *testing.T) {
	f, opts := rollbackFixture(t)
	claudeBefore := agentsRead(t, f.claude)
	previous := agentHookRollbackWrite
	t.Cleanup(func() { agentHookRollbackWrite = previous })
	agentHookRollbackWrite = func(path string, out agentHookOutcome) error {
		if path == f.claude {
			return os.ErrPermission
		}
		return writeAgentHook(path, out)
	}

	var stdout, stderr bytes.Buffer
	reduceAgentHooksForRollback(opts, &stdout, &stderr)

	if agentsRead(t, f.claude) != claudeBefore {
		t.Error("a failed host must be left as it was")
	}
	warning := stderr.String()
	for _, want := range []string{"warning", "claude", "settings.json", "permission denied", "session event --hook claude"} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning missing %q: %s", want, warning)
		}
	}
	if strings.Contains(warning, f.home) {
		t.Errorf("warning leaks the home path: %s", warning)
	}
	if got := brainCommandsByEvent(t, f.codex, "codex"); got["UserPromptSubmit"] != nil {
		t.Errorf("the other hosts must still be reduced: %v", got)
	}
	if rec := loadAgentHookTrust(f.dataDir()).Hosts["claude"]; !rec.Explicit {
		t.Errorf("the failed host keeps its record: %+v", rec)
	}
}

func TestPrepareAgentHooksForRollbackNeedsAPreviousBinary(t *testing.T) {
	f, _ := rollbackFixture(t)
	before := agentsRead(t, f.claude)
	previousHome := agentHooksHomeDir
	t.Cleanup(func() { agentHooksHomeDir = previousHome })
	agentHooksHomeDir = func() (string, error) { return f.home, nil }

	// The test binary has no <executable>.previous: nothing is touched.
	var stdout, stderr bytes.Buffer
	prepareAgentHooksForRollback(config.BrainConfig{Mode: "local", DataDir: f.dataDir()}, &stdout, &stderr)
	if agentsRead(t, f.claude) != before || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("without a previous binary nothing may change: %q %q", stdout.String(), stderr.String())
	}
}

func TestPreviousBinaryVersion(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "brain.exe.previous")
	agentsWrite(t, fake, "not a go binary")
	if _, ok := previousBinaryVersion(fake); ok {
		t.Error("a non-Go file has no version")
	}
	match := buildVersionFlag.FindStringSubmatch(`-s -w -X github.com/levapveeskela/lv24-brain/internal/version.Version=0.31.2 -X x.Commit=abc`)
	if match == nil || match[1] != "0.31.2" {
		t.Errorf("ldflags match = %v", match)
	}
	tests := []struct {
		v    string
		want bool
	}{
		{"0.30.0", true}, {"v0.30.1", true}, {"0.31.0-beta.1", true}, {"1.0.0", true},
		{"0.29.9", false}, {"0.1.0", false}, {"dev", false},
	}
	for _, tt := range tests {
		if got := versionAtLeast(tt.v, agentHookSessionEventMinVersion); got != tt.want {
			t.Errorf("versionAtLeast(%q) = %v, want %v", tt.v, got, tt.want)
		}
	}
}
