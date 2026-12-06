package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	// reflectLatencyEnv turns the measurement on; it starts 2x30 sessions.
	reflectLatencyEnv    = "BRAIN_TEST_REFLECT_LATENCY"
	reflectLatencyRuns   = 30
	reflectLatencyEvents = 1500
)

// seedRealisticLog replaces the event log of the only new session with
// reflectLatencyEvents tool events (a long working session).
func seedRealisticLog(t *testing.T, dataDir string, before []string) {
	t.Helper()
	logs, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "ses-*.jsonl"))
	var fresh []string
	for _, path := range logs {
		if !slices.Contains(before, path) {
			fresh = append(fresh, path)
		}
	}
	if len(fresh) != 1 {
		t.Fatalf("new event logs = %v, want one", fresh)
	}
	ok := true
	var lines, tokens strings.Builder
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	for i := range reflectLatencyEvents {
		raw, err := json.Marshal(domain.SessionEvent{At: at.Add(time.Duration(i) * time.Second), Kind: domain.SessionEventTool,
			Tool: "Bash", OK: &ok, DurationMS: 120, Chars: 40, Hash: domain.SessionTextHash(fmt.Sprintf("go test ./pkg%d", i))})
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(raw)
		lines.WriteByte('\n')
		tokens.WriteByte('t')
	}
	countPath := strings.TrimSuffix(fresh[0], ".jsonl") + ".count"
	for path, content := range map[string]string{fresh[0]: lines.String(), countPath: tokens.String()} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// stopLatencies times reflectLatencyRuns first stops, each of a fresh session
// with a realistic log.
func stopLatencies(t *testing.T, yaml string, wantAsk bool) []time.Duration {
	t.Helper()
	cfgPath, dataDir, checkout := reflectFixture(t, yaml)
	out := make([]time.Duration, 0, reflectLatencyRuns)
	for i := range reflectLatencyRuns {
		nativeID := fmt.Sprintf("lat-%d", i)
		before, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "ses-*.jsonl"))
		startContext(t, cfgPath, checkout, nativeID)
		seedRealisticLog(t, dataDir, before)
		payload := claudeHook(t, nativeID, checkout, "Stop", nil)
		started := time.Now()
		stdout := sendEvent(t, cfgPath, "claude", payload)
		out = append(out, time.Since(started))
		if (stdout != "") != wantAsk {
			t.Fatalf("stop %d printed %q, want ask %v", i, stdout, wantAsk)
		}
	}
	slices.Sort(out)
	return out
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	return sorted[min(len(sorted)-1, int(p*float64(len(sorted))))]
}

// TestStopReflectionAskLatency measures the stop hook with the ask (mode
// agent, every session due, marker written and response printed) against the
// same stop with reflection.mode off, over a 1500-event log. Run with
// BRAIN_TEST_REFLECT_LATENCY=1; the numbers go to the test log.
func TestStopReflectionAskLatency(t *testing.T) {
	if os.Getenv(reflectLatencyEnv) == "" {
		t.Skipf("set %s=1 to measure", reflectLatencyEnv)
	}
	off := stopLatencies(t, "reflection:\n  mode: off\n", false)
	ask := stopLatencies(t, "", true)

	t.Logf("stop, reflection off: p50 %v p95 %v", percentile(off, 0.50), percentile(off, 0.95))
	t.Logf("stop, reflection ask: p50 %v p95 %v", percentile(ask, 0.50), percentile(ask, 0.95))
	t.Logf("added: p50 %v p95 %v", percentile(ask, 0.50)-percentile(off, 0.50), percentile(ask, 0.95)-percentile(off, 0.95))
}
