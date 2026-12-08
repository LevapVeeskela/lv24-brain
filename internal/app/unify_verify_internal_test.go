package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestDigestCheckReconcilesOrFails(t *testing.T) {
	cases := []struct {
		name   string
		counts ProposalDigestCounts
		want   string
		detail string
	}{
		{"reconciles", ProposalDigestCounts{Scanned: 10, Duplicates: 2, TooShort: 1, Skipped: 1, Created: 4, Unchanged: 2}, VerifyPass, "every scanned item"},
		{"truncated", ProposalDigestCounts{Scanned: 10, Created: 10, Truncated: true}, VerifyFail, "stopped at its limit"},
		{"unaccounted", ProposalDigestCounts{Scanned: 10, Duplicates: 2, Created: 5}, VerifyFail, "3 scanned items are not accounted for"},
		// Follow-up F1: items imported in another project or only trashed are
		// dispositions of their own and still reconcile.
		{"imported elsewhere and removed earlier", ProposalDigestCounts{Scanned: 10, Duplicates: 1, ImportedElsewhere: 3, RemovedEarlier: 2, Created: 4}, VerifyPass, "imported elsewhere, removed earlier"},
		{"new counters missing", ProposalDigestCounts{Scanned: 10, Duplicates: 1, Created: 4}, VerifyFail, "5 scanned items are not accounted for"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			check := digestCheck(tc.counts, 0)

			// Assert
			if check.ID != VerifyDigestReconciles || check.Status != tc.want || !strings.Contains(check.Detail, tc.detail) {
				t.Fatalf("check = %+v", check)
			}
		})
	}
}

func TestCompareCountRules(t *testing.T) {
	host := hostSkips{count: 1, runs: 2}
	cases := []struct {
		name    string
		count   ports.SourceCount
		deletes bool
		items   UnifyItems
		host    hostSkips
		want    string
		detail  string
	}{
		{"equal", ports.SourceCount{Live: 5, SkipsCounted: true}, false, UnifyItems{Live: 5}, hostSkips{}, VerifyPass, "same number"},
		{"explained by source and host skips", ports.SourceCount{Live: 8, Skipped: 2, SkipsCounted: true}, false, UnifyItems{Live: 5}, host, VerifyPass, "explain all of them"},
		{"partly explained", ports.SourceCount{Live: 9, Skipped: 2, SkipsCounted: true}, false, UnifyItems{Live: 5}, host, VerifyFail, "explain 3 of the difference of 4"},
		// Skips can hide raw items no store row backs: equal totals are not enough.
		{"equal totals but source skips", ports.SourceCount{Live: 10, Skipped: 2, SkipsCounted: true}, false, UnifyItems{Live: 10}, hostSkips{}, VerifyFail, "explain 2 of the difference of 0"},
		{"equal totals but host skips", ports.SourceCount{Live: 10, SkipsCounted: true}, false, UnifyItems{Live: 10}, host, VerifyFail, "explain 1 of the difference of 0"},
		{"skips unknown, unexplained", ports.SourceCount{Live: 7}, false, UnifyItems{Live: 5}, host, VerifyFail, "does not report what it skips"},
		{"skips unknown, host skips explain", ports.SourceCount{Live: 6}, false, UnifyItems{Live: 5}, host, VerifyPass, "explain all of them"},
		{"store lost memories", ports.SourceCount{Live: 4, SkipsCounted: true}, false, UnifyItems{Live: 5}, hostSkips{}, VerifyFail, "the store holds 4"},
		{"history incomplete", ports.SourceCount{Live: 7, SkipsCounted: true}, false, UnifyItems{Live: 5}, hostSkips{count: 1, incomplete: true}, VerifyFail, "run history is incomplete"},
		{"tombstones match", ports.SourceCount{Live: 5, Deleted: 2, SkipsCounted: true}, true, UnifyItems{Live: 5, Tombstoned: 2}, hostSkips{}, VerifyPass, "same number"},
		{"tombstones differ", ports.SourceCount{Live: 5, Deleted: 1, SkipsCounted: true}, true, UnifyItems{Live: 5, Tombstoned: 2}, hostSkips{}, VerifyFail, "marks 1 deletes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			check := compareCount(UnifyVerifyCheck{ID: VerifySourceCount}, tc.count, tc.deletes, tc.items, tc.host)

			// Assert
			if check.Status != tc.want || !strings.Contains(check.Detail, tc.detail) {
				t.Fatalf("check = %+v", check)
			}
			if check.Numbers["store_live"] != tc.count.Live || check.Numbers["items_live"] != tc.items.Live || check.Numbers["host_skipped"] != tc.host.count {
				t.Fatalf("numbers = %v", check.Numbers)
			}
			if _, shown := check.Numbers["source_skipped"]; shown != tc.count.SkipsCounted {
				t.Fatalf("source_skipped shown = %v, want %v", shown, tc.count.SkipsCounted)
			}
		})
	}
}

func TestConnectionHostSkipsSumsIncrementalRunsAndTakesTheNewestRescan(t *testing.T) {
	// Arrange
	connection := domain.Connection{ID: "mem", Provider: "memory-jsonl"}
	runs := fakeRuns{
		{ConnectionID: "mem", Stats: &domain.RunStats{Skipped: 1}},
		{ConnectionID: "other", Stats: &domain.RunStats{Skipped: 7}},
		{ConnectionID: "mem"},
		{ConnectionID: "mem", Stats: &domain.RunStats{Skipped: 2}},
	}
	full := make(fakeRuns, verifyRunHistory)

	// Act
	incremental, errA := connectionHostSkips(context.Background(), runs, connection, false)
	rescan, errB := connectionHostSkips(context.Background(), runs, connection, true)
	capped, errC := connectionHostSkips(context.Background(), full, connection, false)

	// Assert
	if errA != nil || errB != nil || errC != nil {
		t.Fatal(errA, errB, errC)
	}
	if incremental != (hostSkips{count: 3, runs: 2}) || rescan != (hostSkips{count: 1, runs: 1}) || !capped.incomplete {
		t.Fatalf("incremental %+v, rescan %+v, capped %+v", incremental, rescan, capped)
	}
}

// fakeRuns lists its runs newest first, capped at the limit.
type fakeRuns []domain.ConnectorRun

func (fakeRuns) AppendConnectorRun(context.Context, domain.ConnectorRun) error { return nil }
func (f fakeRuns) ListConnectorRuns(_ context.Context, _ string, limit int) ([]domain.ConnectorRun, error) {
	return f[:min(limit, len(f))], nil
}

func TestVerifyLastRunRules(t *testing.T) {
	connection := domain.Connection{ID: "mem"}
	clean := &domain.RunStats{Seen: 3, Unchanged: 3}
	cases := []struct {
		name   string
		run    *domain.ConnectorRun
		want   string
		detail string
	}{
		{"no run", nil, VerifyFail, "no run of this connection"},
		{"no stats", &domain.ConnectorRun{Status: domain.ConnectorSuccess}, VerifyFail, "recorded no item counts"},
		{"failed", &domain.ConnectorRun{Status: domain.ConnectorFailed, Stats: clean}, VerifyFail, "did not finish ok (failed)"},
		{"truncated", &domain.ConnectorRun{Status: domain.ConnectorPartial, Stats: &domain.RunStats{Seen: 3, Truncated: "budget"}}, VerifyFail, "stopped before the end"},
		{"changes", &domain.ConnectorRun{Status: domain.ConnectorSuccess, Stats: &domain.RunStats{Seen: 3, Upserted: 1}}, VerifyFail, "still found new"},
		{"deletes", &domain.ConnectorRun{Status: domain.ConnectorSuccess, Stats: &domain.RunStats{Seen: 3, Deleted: 1}}, VerifyFail, "still found new"},
		{"clean", &domain.ConnectorRun{Status: domain.ConnectorSuccess, Stats: clean}, VerifyPass, "changed nothing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			check := verifyLastRun(connection, tc.run)

			// Assert
			if check.Status != tc.want || !strings.Contains(check.Detail, tc.detail) {
				t.Fatalf("check = %+v", check)
			}
			if tc.want == VerifyFail && !strings.Contains(check.Detail, "brain connection run mem") {
				t.Fatalf("fail without the run hint: %q", check.Detail)
			}
		})
	}
}

// fakeSource is a memory source whose count and fingerprint are scripted.
type fakeSource struct {
	deletes  bool
	count    ports.SourceCount
	countErr error
}

func (f fakeSource) Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{Provider: "fake", Capabilities: domain.Capabilities{Deletes: f.deletes}}
}
func (fakeSource) Check(context.Context) error { return nil }
func (fakeSource) Read(context.Context, ports.ReadRequest) (ports.ReadBatch, error) {
	return ports.ReadBatch{}, nil
}
func (f fakeSource) CountMemories(context.Context) (ports.SourceCount, error) {
	return f.count, f.countErr
}

type fakeLookup struct {
	source ports.Source
	err    error
}

func (f fakeLookup) Source(context.Context, string) (ports.Source, bool, error) {
	return f.source, f.source != nil, f.err
}

// noCounter is a source without CountMemories.
type noCounter struct{}

func (noCounter) Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{Provider: "fake"}
}
func (noCounter) Check(context.Context) error { return nil }
func (noCounter) Read(context.Context, ports.ReadRequest) (ports.ReadBatch, error) {
	return ports.ReadBatch{}, nil
}

func TestVerifySourceCountApplicability(t *testing.T) {
	a := &App{}
	connection := domain.Connection{ID: "mem"}
	items := UnifyItems{Live: 2}
	cases := []struct {
		name   string
		lookup ports.SourceLookup
		want   string
		detail string
	}{
		{"no lookup", nil, VerifyNotApplicable, "no source lookup"},
		{"build fails", fakeLookup{err: errors.New("bad settings")}, VerifyFail, "could not be built"},
		{"no counter", fakeLookup{source: noCounter{}}, VerifyNotApplicable, "cannot count its store"},
		{"unsupported", fakeLookup{source: fakeSource{countErr: domain.ErrUnsupported}}, VerifyNotApplicable, "cannot count this store cheaply"},
		{"count error", fakeLookup{source: fakeSource{countErr: errors.New("C:/secret/path refused")}}, VerifyFail, "could not be counted"},
		{"unread part", fakeLookup{source: fakeSource{countErr: fmt.Errorf("wrapped: %w", &ports.UnreadPartError{Part: "big.jsonl"})}}, VerifyFail, "skips a part of the store whole (big.jsonl)"},
		{"counted", fakeLookup{source: fakeSource{count: ports.SourceCount{Live: 2, SkipsCounted: true}}}, VerifyPass, "same number"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			check, err := a.verifySourceCount(context.Background(), connection, UnifyVerifyOptions{Sources: tc.lookup}, items)
			if err != nil {
				t.Fatal(err)
			}

			// Assert
			if check.Status != tc.want || !strings.Contains(check.Detail, tc.detail) {
				t.Fatalf("check = %+v", check)
			}
			if strings.Contains(check.Detail, "secret") || strings.Contains(check.Detail, "settings") {
				t.Fatalf("detail leaks the error: %q", check.Detail)
			}
		})
	}
}

func TestFingerprintCheck(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	if check := fingerprintCheck(sum, sum, nil); check.Status != VerifyPass || check.ID != VerifyFingerprint {
		t.Fatalf("equal: %+v", check)
	}
	if check := fingerprintCheck(sum, strings.Repeat("cd", 32), nil); check.Status != VerifyFail {
		t.Fatalf("different: %+v", check)
	}
	inUse := fmt.Errorf("x: %w", ports.ErrStoreInUse)
	if check := fingerprintCheck("", sum, inUse); check.Status != VerifyFail || !strings.Contains(check.Detail, "in use") {
		t.Fatalf("in use: %+v", check)
	}
}

func TestValidateVerifyOptions(t *testing.T) {
	valid := strings.Repeat("AB", 32)
	cases := []struct {
		name string
		opts UnifyVerifyOptions
		ok   bool
	}{
		{"no source", UnifyVerifyOptions{}, false},
		{"negative sample", UnifyVerifyOptions{ConnectionID: "mem", Sample: -1}, false},
		{"bad hex", UnifyVerifyOptions{ConnectionID: "mem", ExpectFingerprint: "xyz"}, false},
		{"fingerprint with sample", UnifyVerifyOptions{ConnectionID: "mem", FingerprintOnly: true, Sample: 3}, false},
		{"fingerprint with expect", UnifyVerifyOptions{ConnectionID: "mem", FingerprintOnly: true, ExpectFingerprint: valid}, false},
		{"upper-case hex", UnifyVerifyOptions{ConnectionID: "mem", ExpectFingerprint: valid}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			err := validateVerifyOptions(&tc.opts)

			// Assert
			if (err == nil) != tc.ok || err != nil && !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if tc.ok && (tc.opts.ExpectFingerprint != strings.ToLower(valid) || tc.opts.Seed != DefaultVerifySeed) {
				t.Fatalf("opts not normalised: %+v", tc.opts)
			}
		})
	}
}
