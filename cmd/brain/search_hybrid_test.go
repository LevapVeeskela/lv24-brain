package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

// jsonData returns the data member of a --json envelope.
func jsonData(t *testing.T, stdout string) []byte {
	t.Helper()
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil || len(envelope.Data) == 0 {
		t.Fatalf("not a JSON envelope (%v):\n%s", err, stdout)
	}
	return envelope.Data
}

func TestSearchHybridAndLexicalExcludeEachOther(t *testing.T) {
	code, _, stderr := runForTest(t, "search", "anything", "--hybrid", "--lexical")
	if code != 2 || !strings.Contains(stderr, "--hybrid and --lexical cannot be combined") {
		t.Fatalf("exit %d, stderr %q; want usage error 2", code, stderr)
	}
}

func TestSearchHybridFlagsReachOptions(t *testing.T) {
	cfgPath, _, _ := codexFixture(t)
	previous := searchOptionsHook
	t.Cleanup(func() { searchOptionsHook = previous })
	var captured []app.SearchOptions
	searchOptionsHook = func(options app.SearchOptions) { captured = append(captured, options) }

	for flag, want := range map[string]app.SearchHybridMode{
		"--hybrid": app.SearchHybridOn, "--lexical": app.SearchHybridOff, "": app.SearchHybridConfig,
	} {
		captured = nil
		args := []string{"search", "Seed", "--config", cfgPath}
		if flag != "" {
			args = append(args, flag)
		}
		if code, _, stderr := runForTest(t, args...); code != 0 {
			t.Fatalf("search %s exited %d: %s", flag, code, stderr)
		}
		if len(captured) != 1 || captured[0].Hybrid != want {
			t.Fatalf("search %s options = %+v, want hybrid mode %v", flag, captured, want)
		}
	}
}

func TestSearchHybridFallbackIsReportedNotFailed(t *testing.T) {
	// Arrange: the fixture brain has embeddings disabled.
	cfgPath, _, _ := codexFixture(t)

	// Act
	code, stdout, stderr := runForTest(t, "search", "Seed", "--config", cfgPath, "--hybrid", "--json")

	// Assert
	if code != 0 {
		t.Fatalf("a fallback must keep exit 0: exit %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stderr, app.HybridFallbackNotice(app.HybridFallbackDisabled)) {
		t.Fatalf("stderr = %q, want the fallback notice", stderr)
	}
	var payload struct {
		Hybrid *struct {
			Requested bool   `json:"requested"`
			Used      bool   `json:"used"`
			Fallback  string `json:"fallback"`
		} `json:"hybrid"`
	}
	if err := json.Unmarshal(jsonData(t, stdout), &payload); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
	if payload.Hybrid == nil || !payload.Hybrid.Requested || payload.Hybrid.Used || payload.Hybrid.Fallback != app.HybridFallbackDisabled {
		t.Fatalf("hybrid = %+v", payload.Hybrid)
	}

	code, stdout, _ = runForTest(t, "search", "Seed", "--config", cfgPath, "--json")
	if code != 0 || strings.Contains(stdout, `"hybrid"`) {
		t.Fatalf("a lexical answer gained a hybrid key: exit %d\n%s", code, stdout)
	}
}

func TestEvalConfigNeedsHybrid(t *testing.T) {
	code, _, stderr := runForTest(t, "eval", "--config", "brain.yaml")
	if code != 2 || !strings.Contains(stderr, "pass --hybrid") {
		t.Fatalf("exit %d, stderr %q; want usage error 2", code, stderr)
	}
}

func TestEvalHybridJSONWithHashEmbedder(t *testing.T) {
	code, stdout, stderr := runForTest(t, "eval", "--fixtures", "../../eval/fixtures", "--hybrid", "--limit", "6", "--json")
	if code != 0 {
		t.Fatalf("eval --hybrid exited %d: %s", code, stderr)
	}
	var payload struct {
		Report struct {
			Metrics json.RawMessage `json:"metrics"`
			Hybrid  *struct {
				Embedder        string          `json:"embedder"`
				GateMeasurement bool            `json:"gate_measurement"`
				Label           string          `json:"label"`
				Metrics         json.RawMessage `json:"metrics"`
				Tasks           []struct {
					ID string `json:"id"`
				} `json:"tasks"`
				Gate struct {
					Measurement bool `json:"measurement"`
					Checks      []struct {
						Name string `json:"name"`
					} `json:"checks"`
				} `json:"gate"`
			} `json:"hybrid"`
		} `json:"report"`
	}
	if err := json.Unmarshal(jsonData(t, stdout), &payload); err != nil {
		t.Fatalf("json: %v", err)
	}
	hybrid := payload.Report.Hybrid
	if hybrid == nil || hybrid.Embedder != "hash-v1" || hybrid.GateMeasurement || hybrid.Gate.Measurement || hybrid.Label == "" {
		t.Fatalf("hybrid column = %+v", hybrid)
	}
	if len(hybrid.Tasks) != 6 || len(hybrid.Gate.Checks) != 6 || len(payload.Report.Metrics) == 0 {
		t.Fatalf("tasks %d checks %d", len(hybrid.Tasks), len(hybrid.Gate.Checks))
	}
}

// enableHybridSetting appends search.hybrid: on to a fixture brain.yaml.
func enableHybridSetting(t *testing.T, cfgPath string) {
	t.Helper()
	file, err := os.OpenFile(cfgPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString("\nsearch:\n  hybrid: \"on\"\n"); err != nil {
		t.Fatal(err)
	}
}

func TestSearchCursorBindsResolvedHybridMode(t *testing.T) {
	// Arrange: a lexical page 1, then search.hybrid: on in brain.yaml.
	cfgPath, _, _ := codexFixture(t)
	searchFixtureNotes(t, cfgPath, "hybridcursormarker", 5)
	code, _, stderr := runForTest(t, "search", "hybridcursormarker", "--config", cfgPath, "--limit", "2")
	if code != 0 {
		t.Fatalf("page 1 exited %d: %s", code, stderr)
	}
	cursor := searchHintCursor(t, stderr)
	enableHybridSetting(t, cfgPath)

	// Act
	code, _, stderr = runForTest(t, "search", "hybridcursormarker", "--config", cfgPath, "--limit", "2", "--cursor", cursor)

	// Assert: the resolved mode changed, so the cursor belongs to another query.
	if code != 2 || !strings.Contains(stderr, "another query") {
		t.Fatalf("exit %d, stderr %q; want the cursor refused with exit 2", code, stderr)
	}
}

func TestSearchCursorRefusesChangedRanking(t *testing.T) {
	// Arrange: search.hybrid: on with embeddings disabled, so every page is a
	// lexical fallback; forge the page-1 cursor to say the page was fused.
	cfgPath, _, _ := codexFixture(t)
	searchFixtureNotes(t, cfgPath, "rankingmarker", 5)
	enableHybridSetting(t, cfgPath)
	code, _, stderr := runForTest(t, "search", "rankingmarker", "--config", cfgPath, "--limit", "2")
	if code != 0 {
		t.Fatalf("page 1 exited %d: %s", code, stderr)
	}
	cursor := searchHintCursor(t, stderr)
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		t.Fatal(err)
	}
	var payload searchCursorPayload
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Ranking != searchRankingLexical {
		t.Fatalf("page-1 cursor = %+v (%v), want ranking %q", payload, err, searchRankingLexical)
	}
	if code, _, stderr := runForTest(t, "search", "rankingmarker", "--config", cfgPath, "--limit", "2", "--cursor", cursor); code != 0 {
		t.Fatalf("same ranking on page 2 must page on: exit %d, %s", code, stderr)
	}
	forged := encodeSearchCursorRanked(payload.Offset, payload.Filter, searchRankingFused)

	// Act
	code, _, stderr = runForTest(t, "search", "rankingmarker", "--config", cfgPath, "--limit", "2", "--cursor", forged)

	// Assert
	if code != 2 || !strings.Contains(stderr, "page 1 was fused, this page is lexical") || !strings.Contains(stderr, "without --cursor") {
		t.Fatalf("exit %d, stderr %q; want the ranking change refused with exit 2", code, stderr)
	}
}

func TestCheckSearchRanking(t *testing.T) {
	if err := checkSearchRanking(0, searchRankingFused, searchRankingLexical); err != nil {
		t.Fatalf("a first page has nothing to compare: %v", err)
	}
	if err := checkSearchRanking(5, searchRankingFused, searchRankingFused); err != nil {
		t.Fatalf("same ranking: %v", err)
	}
	err := checkSearchRanking(5, searchRankingLexical, searchRankingFused)
	if !errors.Is(err, errInvalidSearchCursor) || !errors.Is(err, errSearchRankingChanged) {
		t.Fatalf("err = %v, want an invalid-cursor ranking change", err)
	}
	offset, ranking, err := decodeSearchCursorRanked(encodeSearchCursor(3, "f"), "f")
	if err != nil || offset != 3 || ranking != "" {
		t.Fatalf("lexical cursor = %d %q %v", offset, ranking, err)
	}
}

func TestSearchPageRanking(t *testing.T) {
	for want, report := range map[string]app.HybridReport{
		"":                   {},
		searchRankingFused:   {Requested: true, Used: true},
		searchRankingLexical: {Requested: true, Fallback: app.HybridFallbackDisabled},
	} {
		if got := searchPageRanking(report); got != want {
			t.Fatalf("searchPageRanking(%+v) = %q, want %q", report, got, want)
		}
	}
}
