//go:build realcorpus

// Real-corpus retrieval gate. Unlike the authored fixtures, this test reads a
// live brain data directory and scores it through RunCorpus, the runner of
// `brain eval --corpus`: the search use case of `brain search` with a top-5
// limit, over an index of the curated Markdown kinds only (CorpusIndexedKinds;
// connector dumps and raw items are not indexed, so term statistics differ
// from the live index).
//
// The data directory is never modified: RunCorpus reads the curated records
// through a read-only view of the Markdown store and keeps the index in a
// temporary directory that it removes.
//
// Run:
//
//	BRAIN_DATA_DIR=/path/to/a/copy/of/the/data go test -tags realcorpus ./eval \
//	    -run TestRealQueries -count=1
package eval

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	realQueryFile    = "realqueries.json"
	realQueryCount   = 30
	realQueryTop5Min = 0.80
)

type realOutcome struct {
	Query  CorpusTask
	Rank   int // 1-based within the top 5; 0 when absent.
	MRR    float64
	InTop5 bool
}

// TestRealQueries scores realqueries.json against BRAIN_DATA_DIR. It skips when
// the variable is unset, so the default test run stays hermetic.
func TestRealQueries(t *testing.T) {
	dataDir := strings.TrimSpace(os.Getenv("BRAIN_DATA_DIR"))
	if dataDir == "" {
		t.Skip("BRAIN_DATA_DIR is not set; skipping the real-corpus gate")
	}
	if err := CheckCorpusLayout(dataDir); err != nil {
		t.Fatalf("BRAIN_DATA_DIR: %v", err)
	}
	fixture, err := LoadTasks(filepath.Join(".", realQueryFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateRealQueries(fixture); err != nil {
		t.Fatal(err)
	}

	report, err := RunCorpus(context.Background(), dataDir, fixture, CorpusOptions{})
	if err != nil {
		t.Fatalf("score the live corpus: %v", err)
	}
	outcomes := make([]realOutcome, 0, len(report.Tasks))
	for index, task := range report.Tasks {
		outcome := realOutcome{Query: fixture.Queries[index], Rank: task.FirstExpectedRank, InTop5: task.FirstExpectedRank > 0}
		if outcome.InTop5 {
			outcome.MRR = 1 / float64(task.FirstExpectedRank)
		}
		outcomes = append(outcomes, outcome)
	}

	summary := summarizeReal(outcomes)
	fmt.Printf("real corpus: %d queries over %d indexed documents\n", len(outcomes), report.Records)
	fmt.Printf("top-1 %.3f  top-5 %.3f  MRR@5 %.3f\n", summary.top1, summary.top5, summary.mrr)
	printRealKinds(summarizeRealByKind(outcomes), []string{"decision", "attempt", "note", "handoff"})
	printRealWorst(outcomes, 5)

	if summary.top5 < realQueryTop5Min {
		t.Errorf("top-5 %.3f is below the %.2f gate", summary.top5, realQueryTop5Min)
	}
}

type realSummary struct {
	top1, top5, mrr float64
	top1Count       int
	top5Count       int
}

func summarizeReal(outcomes []realOutcome) realSummary {
	summary := realSummary{}
	if len(outcomes) == 0 {
		return summary
	}
	for _, outcome := range outcomes {
		summary.mrr += outcome.MRR
		if outcome.Rank == 1 {
			summary.top1Count++
		}
		if outcome.InTop5 {
			summary.top5Count++
		}
	}
	total := float64(len(outcomes))
	summary.top1 = float64(summary.top1Count) / total
	summary.top5 = float64(summary.top5Count) / total
	summary.mrr /= total
	return summary
}

// summarizeRealByKind groups the outcomes by the kind encoded in the expected
// id, so the fixture needs no duplicated metadata.
func summarizeRealByKind(outcomes []realOutcome) map[string]realSummary {
	groups := make(map[string][]realOutcome, 4)
	for _, outcome := range outcomes {
		kind := realKind(outcome.Query.ExpectedID)
		groups[kind] = append(groups[kind], outcome)
	}
	report := make(map[string]realSummary, len(groups))
	for kind, group := range groups {
		report[kind] = summarizeReal(group)
	}
	return report
}

// printRealKinds reports retrieval per record kind. The kind is the id prefix,
// so the fixture does not need to duplicate metadata the id already carries.
func printRealKinds(report map[string]realSummary, order []string) {
	fmt.Println("by kind:")
	for _, kind := range order {
		summary := report[kind]
		fmt.Printf("  %-8s top-1 %.2f  top-5 %.2f  MRR %.3f\n",
			kind, summary.top1, summary.top5, summary.mrr)
	}
}

// printRealWorst lists the queries that missed the top hit: absent results
// first, then the deepest ranks. Perfect hits are not filler.
func printRealWorst(outcomes []realOutcome, count int) {
	worst := make([]realOutcome, 0, len(outcomes))
	for _, outcome := range outcomes {
		if outcome.Rank != 1 {
			worst = append(worst, outcome)
		}
	}
	sort.SliceStable(worst, func(left, right int) bool {
		// An absent hit is worse than any rank; the rest go deepest first.
		if (worst[left].Rank == 0) != (worst[right].Rank == 0) {
			return worst[left].Rank == 0
		}
		return worst[left].Rank > worst[right].Rank
	})
	if count > len(worst) {
		count = len(worst)
	}
	fmt.Printf("missed top-1: %d (showing up to %d)\n", len(worst), count)
	if count == 0 {
		fmt.Println("  none")
		return
	}
	for _, outcome := range worst[:count] {
		rank := "not in top 5"
		if outcome.Rank > 0 {
			rank = fmt.Sprintf("rank %d", outcome.Rank)
		}
		fmt.Printf("  %-12s %s :: %q\n", rank, outcome.Query.Project, outcome.Query.Query)
	}
}

// validateRealQueries adds the rules of the committed real-query set to the
// general task-file rules: a fixed count, one expected id per query, a note
// that explains the label, no repeated query or label, a known record kind.
func validateRealQueries(f TaskFile) error {
	if len(f.Queries) != realQueryCount {
		return fmt.Errorf("realqueries: %d queries, want %d; update the constant with the fixture", len(f.Queries), realQueryCount)
	}
	queries := make(map[string]string, len(f.Queries))
	labels := make(map[string]string, len(f.Queries))
	for index, query := range f.Queries {
		where := fmt.Sprintf("query %d", index+1)
		project := strings.TrimSpace(query.Project)
		text := strings.TrimSpace(query.Query)
		expected := strings.TrimSpace(query.ExpectedID)
		switch {
		case expected == "" || len(query.ExpectedIDs) > 0:
			return fmt.Errorf("realqueries: %s: exactly one expected_id is required", where)
		case strings.TrimSpace(query.Note) == "":
			return fmt.Errorf("realqueries: %s: note is required", where)
		case text != query.Query:
			return fmt.Errorf("realqueries: %s: query has surrounding whitespace", where)
		case expected != query.ExpectedID:
			return fmt.Errorf("realqueries: %s: expected_id has surrounding whitespace", where)
		}
		key := project + "\x00" + text
		if previous, duplicate := queries[key]; duplicate {
			return fmt.Errorf("realqueries: %s repeats the query of %s", where, previous)
		}
		queries[key] = where
		if previous, duplicate := labels[expected]; duplicate {
			return fmt.Errorf("realqueries: %s repeats the expected id of %s", where, previous)
		}
		labels[expected] = where
		if kind := realKind(expected); kind == "" {
			return fmt.Errorf("realqueries: %s: expected_id %q has no known record kind", where, expected)
		}
	}
	return nil
}

// realKind returns the record kind encoded in an id, or an empty string when
// the id is not one of the four curated kinds the fixture may label.
func realKind(id string) string {
	for _, kind := range []string{"decision", "attempt", "note", "handoff"} {
		if strings.HasPrefix(id, kind+"-") {
			return kind
		}
	}
	return ""
}
