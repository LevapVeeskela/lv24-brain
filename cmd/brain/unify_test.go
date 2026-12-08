package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestUnifyHelpAndUsage(t *testing.T) {
	code, out, _ := runForTest(t, "unify", "help")
	if code != 0 || !strings.Contains(out, "brain unify report [--source <connection>]") {
		t.Fatalf("help: %d %s", code, out)
	}
	if code, _, errOut := runForTest(t, "unify"); code != 2 || !strings.Contains(errOut, "Usage:") {
		t.Fatalf("no action: %d %s", code, errOut)
	}
	if code, _, errOut := runForTest(t, "unify", "merge"); code != 2 || !strings.Contains(errOut, `unknown action "merge"`) {
		t.Fatalf("unknown action: %d %s", code, errOut)
	}
}

func TestUnifyReportLocalModeEmptyAndUnknownSource(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	if code, _, errOut := runForTest(t, "init", "--mode", "local", "--data-dir", dataDir); code != 0 {
		t.Fatalf("init: %s", errOut)
	}

	code, out, errOut := runForTest(t, "unify", "report", "--json", "--config", cfg)

	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	report := connectionJSON[struct {
		Vectors     map[string]any   `json:"vectors"`
		Connections []map[string]any `json:"connections"`
	}](t, out)
	if report.Vectors["status"] != "off" || len(report.Connections) != 0 {
		t.Fatalf("report = %+v", report)
	}
	code, _, errOut = runForTest(t, "unify", "report", "--source", "missing", "--config", cfg)
	if code != 2 || !strings.Contains(errOut, `unknown connection "missing"`) {
		t.Fatalf("unknown source: %d %s", code, errOut)
	}
}

func TestUnifyReportServerModeRefused(t *testing.T) {
	cfg, _ := connectionConfig(t, config.ModeServer)
	code, _, errOut := runForTest(t, "unify", "report", "--config", cfg)
	if code != 2 || !strings.Contains(errOut, "needs local or git mode") {
		t.Fatalf("server mode: %d %s", code, errOut)
	}
}

func unifyReportFixture(vectorsOn bool) app.UnifyReport {
	entry := app.UnifyConnection{
		ConnectionID: "mem", Provider: "memory-jsonl", ProjectID: "demo",
		Items:     app.UnifyItems{Live: 100, Tombstoned: 2},
		LastRun:   &app.UnifyRun{StartedAt: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), Status: "success", Seen: 100, Upserted: 100},
		Digest:    app.UnifyDigest{Scanned: 100, Duplicates: 10, NearDuplicates: 3, VectorNearDuplicates: 1, WouldPropose: 87},
		Proposals: app.UnifyProposals{Pending: 80, Promoted: 7},
	}
	report := app.UnifyReport{Vectors: app.UnifyVectorState{Status: app.UnifyVectorsOff, Reason: "embeddings are disabled"}}
	if vectorsOn {
		space := domain.VectorSpace{Model: "fake-embed", Dim: 4, Metric: domain.VectorMetricCosine, Normalised: true}
		report.Vectors = app.UnifyVectorState{Status: app.UnifyVectorsOn, ActiveSpace: &space}
		entry.Vectors = &app.UnifyVectors{Reused: 5, ReEmbedded: 2, SourceSpace: space, SpaceStatus: app.SourceSpaceEqual}
		entry.Digest.VectorSignal = &app.MemoryVectorSignal{On: true}
	}
	report.Connections = []app.UnifyConnection{entry}
	return report
}

func TestRenderUnifyReport(t *testing.T) {
	off := renderUnifyReport(unifyReportFixture(false))
	for _, want := range []string{"vectors: off (embeddings are disabled)", "3 (1)", "off", "last run", "100 seen"} {
		if !strings.Contains(off, want) {
			t.Fatalf("off render lacks %q:\n%s", want, off)
		}
	}
	on := renderUnifyReport(unifyReportFixture(true))
	for _, want := range []string{"vectors: on (active space fake-embed/4/cosine)", "source space fake-embed/4/cosine (equal)", "vector signal on"} {
		if !strings.Contains(on, want) {
			t.Fatalf("on render lacks %q:\n%s", want, on)
		}
	}
	empty := renderUnifyReport(app.UnifyReport{Vectors: app.UnifyVectorState{Status: app.UnifyVectorsOff, Reason: "x"}})
	if !strings.Contains(empty, "no memory connection") {
		t.Fatalf("empty render:\n%s", empty)
	}
}

func TestUnifyReportJSONKeysAreSnakeCase(t *testing.T) {
	data, err := json.Marshal(unifyReportFixture(true))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"vector_near_duplicates":1`, `"would_propose":87`, `"re_embedded":2`, `"not_embedded":0`,
		`"space_status":"equal"`, `"last_run":`, `"active_space":`, `"tombstoned":2`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("JSON lacks %s: %s", want, data)
		}
	}
}

func TestJSONMemoryDigestCarriesVectorCounts(t *testing.T) {
	digest := memoryDigestFixture()
	digest.Counts.VectorNearDuplicates = 1
	digest.VectorSignal = &app.MemoryVectorSignal{Reason: "embeddings are disabled"}
	data, err := json.Marshal(toJSONMemoryProposalDigest(digest, "all", false))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Counts       map[string]any `json:"counts"`
		VectorSignal map[string]any `json:"vector_signal"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Counts["vector_near_duplicates"] != 1.0 || decoded.Counts["near_duplicates"] != 1.0 ||
		decoded.VectorSignal["on"] != false || decoded.VectorSignal["reason"] != "embeddings are disabled" {
		t.Fatalf("decoded = %+v", decoded)
	}
	text := renderProposalDigest(digest, "all")
	if !strings.Contains(text, "near duplicates: 1 (by vector: 1)") || !strings.Contains(text, "vector signal: off (embeddings are disabled)") {
		t.Fatalf("render:\n%s", text)
	}
}

// The memory digest JSON keeps the key order of the plain digest JSON and
// appends the new keys at the end (review finding 3).
func TestJSONMemoryDigestKeepsKeyOrder(t *testing.T) {
	digest := memoryDigestFixture()
	digest.VectorSignal = &app.MemoryVectorSignal{On: true}
	memory, err := json.Marshal(toJSONMemoryProposalDigest(digest, "all", false))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := json.Marshal(toJSONProposalDigest(digest, "all", false))
	if err != nil {
		t.Fatal(err)
	}
	wantTop := append(jsonKeyOrder(t, plain), "vector_signal")
	if got := jsonKeyOrder(t, memory); strings.Join(got, ",") != strings.Join(wantTop, ",") {
		t.Fatalf("top-level keys = %v, want %v", got, wantTop)
	}
	var memoryDoc, plainDoc struct {
		Counts json.RawMessage `json:"counts"`
	}
	if err := json.Unmarshal(memory, &memoryDoc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(plain, &plainDoc); err != nil {
		t.Fatal(err)
	}
	wantCounts := append(jsonKeyOrder(t, plainDoc.Counts), "vector_near_duplicates", "imported_elsewhere", "removed_earlier")
	if got := jsonKeyOrder(t, memoryDoc.Counts); strings.Join(got, ",") != strings.Join(wantCounts, ",") {
		t.Fatalf("counts keys = %v, want %v", got, wantCounts)
	}
}

// jsonKeyOrder returns the top-level keys of a JSON object in byte order.
func jsonKeyOrder(t *testing.T, data []byte) []string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, token.(string))
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

// The table carries SKIP and marks a dry run that hit its limit (finding 4).
func TestRenderUnifyReportSkipAndTruncated(t *testing.T) {
	report := unifyReportFixture(false)
	report.Connections[0].Digest.Skipped = 5
	report.Connections[0].Digest.Truncated = true
	text := renderUnifyReport(report)
	if !strings.Contains(text, "SKIP") || !strings.Contains(text, "87+") {
		t.Fatalf("render:\n%s", text)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"skipped":5`) || !strings.Contains(string(data), `"truncated":true`) {
		t.Fatalf("JSON: %s", data)
	}
}
