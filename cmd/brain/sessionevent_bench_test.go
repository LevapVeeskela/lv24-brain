package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"testing"
	"time"
)

// TestSessionEventSpawnLatency measures `brain session event` for a tool
// event as an agent runs it: a fresh process per event (spec S1 §6.3, budget
// 50 ms p95). It builds the binary into a temp directory, so it is opt-in:
//
//	BRAIN_SESSION_EVENT_BENCH=1 go test -count=1 -run TestSessionEventSpawnLatency -v ./cmd/brain/
//
// BRAIN_SESSION_EVENT_BENCH_N sets the number of spawns per case (default
// 200). Besides the full path it times three baselines that split the cost:
// process start (`brain version`), start plus stdin decoding (BRAIN_HOOK_OFF,
// which returns before the config is read) and start plus config and
// pointer lookup (a session without a pointer, which appends nothing).
func TestSessionEventSpawnLatency(t *testing.T) {
	if os.Getenv("BRAIN_SESSION_EVENT_BENCH") == "" {
		t.Skip("set BRAIN_SESSION_EVENT_BENCH=1 to measure the spawned hook")
	}
	runs := 200
	if value, err := strconv.Atoi(os.Getenv("BRAIN_SESSION_EVENT_BENCH_N")); err == nil && value > 0 {
		runs = value
	}
	binary := filepath.Join(t.TempDir(), "brain")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	cfgPath, _, checkout := sessionEventFixture(t, "")
	sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{
		"session_id": "bench", "cwd": checkout, "hook_event_name": "SessionStart",
	}))
	tool := hookPayload(t, map[string]any{
		"session_id": "bench", "cwd": checkout, "hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "go test ./..."}, "tool_response": map[string]any{"stdout": "ok"},
		"duration_ms": 1200,
	})
	miss := hookPayload(t, map[string]any{
		"session_id": "no-pointer", "cwd": checkout, "hook_event_name": "PostToolUse", "tool_name": "Bash",
	})
	eventArgs := []string{"session", "event", "--hook", "claude", "--config", cfgPath}
	cases := []struct {
		name  string
		args  []string
		stdin string
		env   []string
	}{
		{"process start (brain version)", []string{"version"}, "", nil},
		{"start + stdin (BRAIN_HOOK_OFF)", eventArgs, tool, []string{"BRAIN_HOOK_OFF=1"}},
		{"start + config + pointer miss", eventArgs, miss, nil},
		{"full tool event (append)", eventArgs, tool, nil},
	}
	for _, tc := range cases {
		durations := make([]time.Duration, 0, runs)
		for i := 0; i < runs; i++ {
			cmd := exec.Command(binary, tc.args...)
			cmd.Stdin = bytes.NewReader([]byte(tc.stdin))
			cmd.Env = append(os.Environ(), append([]string{"BRAIN_HOOK_OFF="}, tc.env...)...)
			begin := time.Now()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", tc.name, err, out)
			}
			durations = append(durations, time.Since(begin))
		}
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		p50 := durations[len(durations)*50/100]
		p95 := durations[min(len(durations)-1, len(durations)*95/100)]
		t.Logf("%-32s n=%d p50=%6.1fms p95=%6.1fms", tc.name, runs,
			float64(p50.Microseconds())/1000, float64(p95.Microseconds())/1000)
	}
}
