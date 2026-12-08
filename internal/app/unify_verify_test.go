package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/jsonl"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// registryLookup builds the real source of a stored connection.
type registryLookup struct {
	connections ports.ConnectionStore
	wrap        func(ports.Source) ports.Source
}

func (l registryLookup) Source(ctx context.Context, id string) (ports.Source, bool, error) {
	connection, err := l.connections.Get(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	source, err := connectorbuild.Builtin().Build(connection, connectorbuild.Deps{})
	if err != nil {
		return nil, false, err
	}
	if l.wrap != nil {
		source = l.wrap(source)
	}
	return source, true, nil
}

// readOnlySource hides every optional interface, like a network store.
type readOnlySource struct{ ports.Source }

func verifyOptions(t *testing.T, m *memoryFixture, opts app.UnifyVerifyOptions) app.UnifyVerifyOptions {
	t.Helper()
	connections, err := fsstore.NewConnectionStore(m.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if opts.ConnectionID == "" {
		opts.ConnectionID = "mem"
	}
	opts.MemoryProviders = connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory)
	opts.Runs = m.store
	if opts.Sources == nil {
		opts.Sources = registryLookup{connections: connections}
	}
	return opts
}

func runVerify(t *testing.T, a *app.App, m *memoryFixture, opts app.UnifyVerifyOptions) app.UnifyVerifyResult {
	t.Helper()
	result, err := a.UnifyVerify(context.Background(), verifyOptions(t, m, opts))
	if err != nil {
		t.Fatalf("UnifyVerify: %v", err)
	}
	return result
}

func checkOf(t *testing.T, result app.UnifyVerifyResult, id string) app.UnifyVerifyCheck {
	t.Helper()
	for _, check := range result.Checks {
		if check.ID == id {
			return check
		}
	}
	t.Fatalf("no check %s in %+v", id, result.Checks)
	return app.UnifyVerifyCheck{}
}

func expectStatus(t *testing.T, result app.UnifyVerifyResult, id, status string) app.UnifyVerifyCheck {
	t.Helper()
	check := checkOf(t, result, id)
	if check.Status != status {
		t.Fatalf("%s = %s (%s), want %s", id, check.Status, check.Detail, status)
	}
	return check
}

func appendRaw(t *testing.T, path string, lines ...string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	for _, line := range lines {
		if _, err := file.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

// treeDigest hashes every file of root with its relative name.
func treeDigest(t *testing.T, root string) string {
	t.Helper()
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if strings.HasSuffix(entry.Name(), "-shm") {
			// SQLite's shared-memory file of the search index changes on a
			// read of a WAL database (the identity lookup); it holds no data.
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		_, _ = hash.Write([]byte(filepath.ToSlash(rel) + "\x00"))
		_, _ = hash.Write(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

const verifyDecisionText = "We decided to keep the journal in JSON Lines because appends never rewrite history and merges stay simple."

// TestUnifyVerifyEndToEnd walks a connection from no run to a verified
// import, then breaks it: a changed memory and a deleted one.
func TestUnifyVerifyEndToEnd(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	texts := []string{distinctMemory(1), distinctMemory(2), distinctMemory(3), distinctMemory(4), distinctMemory(5), verifyDecisionText, "Short note."}
	m.write(t, texts...)
	appendRaw(t, m.file, "not json")
	a := unifyApp(t, m, nil)

	// Act + Assert: nothing read yet.
	before := runVerify(t, a, m, app.UnifyVerifyOptions{})
	expectStatus(t, before, app.VerifyDigestReconciles, app.VerifyPass)
	expectStatus(t, before, app.VerifySourceCount, app.VerifyFail)
	expectStatus(t, before, app.VerifyLastRunClean, app.VerifyFail)
	if before.Passed {
		t.Fatal("an unread connection passed")
	}

	// The first run stores everything, so it is not clean yet.
	m.run(t)
	first := runVerify(t, a, m, app.UnifyVerifyOptions{})
	expectStatus(t, first, app.VerifyLastRunClean, app.VerifyFail)

	// The second run changes nothing: the import is verified; the rejected
	// line is the whole difference between the store and the raw zone.
	m.run(t)
	m.digest(t, true)
	note := promote(t, a, m, "m-000")
	decision := promote(t, a, m, "m-005")
	dataBefore, fileBefore := treeDigest(t, m.dataDir), treeDigest(t, filepath.Dir(m.file))
	clean := runVerify(t, a, m, app.UnifyVerifyOptions{Sample: 5})
	if !clean.Passed || clean.ProjectID != "demo" || clean.Provider != "memory-jsonl" {
		t.Fatalf("clean = %+v", clean)
	}
	count := expectStatus(t, clean, app.VerifySourceCount, app.VerifyPass)
	if count.Numbers["store_live"] != 8 || count.Numbers["items_live"] != 7 || count.Numbers["source_skipped"] != 1 {
		t.Fatalf("count numbers = %v", count.Numbers)
	}
	sample := expectStatus(t, clean, app.VerifySampleMatches, app.VerifyPass)
	if sample.Numbers["sampled"] != 2 || sample.Numbers["matched"] != 2 || !strings.Contains(sample.Detail, "only 2 promoted records exist, all sampled") {
		t.Fatalf("sample = %+v", sample)
	}
	if treeDigest(t, m.dataDir) != dataBefore || treeDigest(t, filepath.Dir(m.file)) != fileBefore {
		t.Fatal("verify changed the data directory or the store")
	}

	// A changed memory no longer matches its note; a deleted one is missing.
	texts[0] = distinctMemory(99)
	m.write(t, texts...)
	appendRaw(t, m.file, `{"id":"m-005","deleted":true}`)
	m.run(t)
	broken := runVerify(t, a, m, app.UnifyVerifyOptions{Sample: 5})
	sample = expectStatus(t, broken, app.VerifySampleMatches, app.VerifyFail)
	if !slices.Equal(sample.MismatchIDs, []string{note}) || sample.Numbers["missing_item"] != 1 {
		t.Fatalf("sample = %+v (decision %s)", sample, decision)
	}
	for _, check := range broken.Checks {
		if strings.Contains(check.Detail, "Memory 99") || strings.Contains(check.Detail, m.file) {
			t.Fatalf("detail leaks content or a path: %q", check.Detail)
		}
	}
	if broken.Passed {
		t.Fatal("a mismatched sample passed")
	}
}

func promote(t *testing.T, a *app.App, m *memoryFixture, lineID string) string {
	t.Helper()
	result, err := a.Promote(context.Background(), app.PromoteOptions{
		ProposalID: domain.ProposalID("demo", "mem", m.id(lineID)), ProjectID: "demo", Yes: true,
	})
	if err != nil {
		t.Fatalf("promote %s: %v", lineID, err)
	}
	return result.Record.ID
}

func TestUnifyVerifySampleWithoutRecordsFails(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	m.write(t, distinctMemory(1))
	m.run(t)
	m.run(t)
	a := unifyApp(t, m, nil)

	// Act
	result := runVerify(t, a, m, app.UnifyVerifyOptions{Sample: 3})

	// Assert
	check := expectStatus(t, result, app.VerifySampleMatches, app.VerifyFail)
	if !strings.Contains(check.Detail, "no promoted record") || result.Passed || check.Numbers["sampled"] != 0 {
		t.Fatalf("check = %+v", check)
	}
}

func TestUnifyVerifyFingerprint(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	m.write(t, distinctMemory(1), distinctMemory(2))
	m.run(t)
	m.run(t)
	a := unifyApp(t, m, nil)

	// Act
	only := runVerify(t, a, m, app.UnifyVerifyOptions{FingerprintOnly: true})
	same := runVerify(t, a, m, app.UnifyVerifyOptions{ExpectFingerprint: strings.ToUpper(only.Fingerprint)})
	appendRaw(t, m.file, `{"id":"m-009","text":"`+distinctMemory(3)+`"}`)
	changed := runVerify(t, a, m, app.UnifyVerifyOptions{ExpectFingerprint: only.Fingerprint})

	// Assert
	if len(only.Fingerprint) != 64 || len(only.Checks) != 0 || !only.Passed {
		t.Fatalf("fingerprint only = %+v", only)
	}
	expectStatus(t, same, app.VerifyFingerprint, app.VerifyPass)
	expectStatus(t, changed, app.VerifyFingerprint, app.VerifyFail)
	if changed.Passed || changed.Fingerprint == only.Fingerprint {
		t.Fatalf("changed = %+v", changed)
	}
}

func TestUnifyVerifyUsageErrors(t *testing.T) {
	// Arrange
	ctx := context.Background()
	m := newMemoryFixture(t)
	m.write(t, distinctMemory(1))
	connections, err := fsstore.NewConnectionStore(m.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.Create(ctx, domain.Connection{ID: "tracker", Provider: "github", Projects: []string{"demo"},
		Settings: map[string]string{"repo": "example/demo"}}); err != nil {
		t.Fatal(err)
	}
	a := unifyApp(t, m, nil)
	network := registryLookup{connections: connections, wrap: func(s ports.Source) ports.Source { return readOnlySource{s} }}
	cases := map[string]app.UnifyVerifyOptions{
		"unknown connection":     {ConnectionID: "missing"},
		"not a memory source":    {ConnectionID: "tracker"},
		"unknown project":        {ProjectID: "nowhere"},
		"fingerprint of network": {FingerprintOnly: true, Sources: network},
		"expect on network":      {ExpectFingerprint: strings.Repeat("0", 64), Sources: network},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			_, err := a.UnifyVerify(ctx, verifyOptions(t, m, opts))

			// Assert
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want a validation error", err)
			}
		})
	}
}

func TestUnifyVerifySourceCountNotApplicableWithoutCounter(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	m.write(t, distinctMemory(1))
	m.run(t)
	m.run(t)
	connections, err := fsstore.NewConnectionStore(m.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	a := unifyApp(t, m, nil)
	network := registryLookup{connections: connections, wrap: func(s ports.Source) ports.Source { return readOnlySource{s} }}

	// Act
	result := runVerify(t, a, m, app.UnifyVerifyOptions{Sources: network})

	// Assert
	expectStatus(t, result, app.VerifySourceCount, app.VerifyNotApplicable)
	if !result.Passed {
		t.Fatalf("not applicable failed the result: %+v", result)
	}
}

// hostRejectMarker makes hostRejecting blank an item's title, which the
// host's item validation refuses.
const hostRejectMarker = "host-reject-marker"

// hostRejecting wraps a memory source: an item whose body holds
// hostRejectMarker loses its title, so the host skips it. With rescan the
// first Read of each run ignores the checkpoints, like a store without a
// change marker.
type hostRejecting struct {
	ports.Source
	rescan, started bool
}

func (h *hostRejecting) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if h.rescan && !h.started {
		req.Checkpoints = nil
	}
	h.started = true
	batch, err := h.Source.Read(ctx, req)
	for index := range batch.Items {
		if strings.Contains(batch.Items[index].Body, hostRejectMarker) {
			batch.Items[index].Title = ""
		}
	}
	return batch, err
}

// rescanCounter reports its wrapped count as one of a rescanning store.
type rescanCounter struct{ ports.Source }

func (r rescanCounter) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	count, err := r.Source.(ports.SourceCounter).CountMemories(ctx)
	count.Rescans = true
	return count, err
}

func useHostRejecting(t *testing.T, m *memoryFixture, rescan bool) {
	t.Helper()
	entry, err := connectorbuild.Builtin().Lookup(jsonl.Name)
	if err != nil {
		t.Fatal(err)
	}
	inner := entry.Factory
	entry.Factory = func(conn domain.Connection, deps connectorbuild.Deps) (ports.Source, error) {
		source, err := inner(conn, deps)
		if err != nil {
			return nil, err
		}
		return &hostRejecting{Source: source, rescan: rescan}, nil
	}
	registry := connectorbuild.NewRegistry()
	if err := registry.RegisterEntry(entry); err != nil {
		t.Fatal(err)
	}
	m.host.Registry = registry
	// Run records are keyed by their start time: a ticking clock keeps
	// one record per run.
	tick := m.clock
	m.host.Now = func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	}
}

// TestUnifyVerifyHostSkipsOfEarlierRunsExplainTheCount: a memory the host
// rejects on the first run is not read again by an incremental source, so
// the skips of every run explain the count; a rescanning source rejects it
// on every run, so only the newest run counts.
func TestUnifyVerifyHostSkipsOfEarlierRunsExplainTheCount(t *testing.T) {
	for _, rescan := range []bool{false, true} {
		t.Run(map[bool]string{false: "incremental", true: "rescan"}[rescan], func(t *testing.T) {
			// Arrange
			m := newMemoryFixture(t)
			m.write(t, distinctMemory(1), distinctMemory(2), "This memory carries the "+hostRejectMarker+" and the host refuses it.")
			useHostRejecting(t, m, rescan)
			first := m.run(t)
			second := m.run(t)
			a := unifyApp(t, m, nil)
			connections, err := fsstore.NewConnectionStore(m.dataDir)
			if err != nil {
				t.Fatal(err)
			}
			lookup := registryLookup{connections: connections}
			if rescan {
				lookup.wrap = func(s ports.Source) ports.Source { return rescanCounter{s} }
			}

			// Act
			result := runVerify(t, a, m, app.UnifyVerifyOptions{Sources: lookup})

			// Assert
			if first.Skipped != 1 || second.Skipped != map[bool]int{false: 0, true: 1}[rescan] {
				t.Fatalf("runs skipped %d then %d", first.Skipped, second.Skipped)
			}
			expectStatus(t, result, app.VerifyDigestReconciles, app.VerifyPass)
			count := expectStatus(t, result, app.VerifySourceCount, app.VerifyPass)
			expectStatus(t, result, app.VerifyLastRunClean, app.VerifyPass)
			if count.Numbers["store_live"] != 3 || count.Numbers["items_live"] != 2 || count.Numbers["host_skipped"] != 1 {
				t.Fatalf("count numbers = %v", count.Numbers)
			}
		})
	}
}

// TestUnifyVerifySampleFollowsThePromoteMapping: a decision promoted as a
// note and a memory promoted as an attempt compare against the text promote
// derives for that kind; a sample of records whose memories are gone fails.
func TestUnifyVerifySampleFollowsThePromoteMapping(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	m.write(t, verifyDecisionText, distinctMemory(1))
	m.run(t)
	m.run(t)
	m.digest(t, true)
	a := unifyApp(t, m, nil)
	asNote := promoteAs(t, a, m, "m-000", domain.ProposalNote)
	asAttempt := promoteAs(t, a, m, "m-001", domain.ProposalAttempt)

	// Act
	mapped := runVerify(t, a, m, app.UnifyVerifyOptions{Sample: 5})
	appendRaw(t, m.file, `{"id":"m-000","deleted":true}`, `{"id":"m-001","deleted":true}`)
	m.run(t)
	gone := runVerify(t, a, m, app.UnifyVerifyOptions{Sample: 5})

	// Assert
	sample := expectStatus(t, mapped, app.VerifySampleMatches, app.VerifyPass)
	if sample.Numbers["matched"] != 2 || sample.Numbers["not_comparable"] != 0 {
		t.Fatalf("mapped sample = %+v (records %s, %s)", sample, asNote, asAttempt)
	}
	sample = expectStatus(t, gone, app.VerifySampleMatches, app.VerifyFail)
	if sample.Numbers["missing_item"] != 2 || sample.Numbers["matched"] != 0 || !strings.Contains(sample.Detail, "no sampled record could be compared") {
		t.Fatalf("gone sample = %+v", sample)
	}
}

func promoteAs(t *testing.T, a *app.App, m *memoryFixture, lineID string, kind domain.ProposalKind) string {
	t.Helper()
	result, err := a.Promote(context.Background(), app.PromoteOptions{
		ProposalID: domain.ProposalID("demo", "mem", m.id(lineID)), ProjectID: "demo", Yes: true, As: kind,
	})
	if err != nil {
		t.Fatalf("promote %s as %s: %v", lineID, kind, err)
	}
	return result.Record.ID
}

// TestUnifyVerifyStoreInUse: an expected fingerprint of a store held open
// fails its check and keeps the others; --fingerprint alone is an error.
func TestUnifyVerifyStoreInUse(t *testing.T) {
	// Arrange
	m := newMemoryFixture(t)
	m.write(t, distinctMemory(1))
	m.run(t)
	m.run(t)
	a := unifyApp(t, m, nil)
	connections, err := fsstore.NewConnectionStore(m.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	inUse := registryLookup{connections: connections, wrap: func(s ports.Source) ports.Source { return inUseSource{s} }}

	// Act
	result := runVerify(t, a, m, app.UnifyVerifyOptions{ExpectFingerprint: strings.Repeat("0", 64), Sources: inUse})
	_, onlyErr := a.UnifyVerify(context.Background(), verifyOptions(t, m, app.UnifyVerifyOptions{FingerprintOnly: true, Sources: inUse}))

	// Assert
	check := expectStatus(t, result, app.VerifyFingerprint, app.VerifyFail)
	if !strings.Contains(check.Detail, "in use") || len(result.Checks) != 4 || result.Passed {
		t.Fatalf("result = %+v", result)
	}
	if !errors.Is(onlyErr, ports.ErrStoreInUse) || errors.Is(onlyErr, domain.ErrValidation) {
		t.Fatalf("fingerprint only: %v", onlyErr)
	}
}

// inUseSource fingerprints like a SQLite store with a side file.
type inUseSource struct{ ports.Source }

func (inUseSource) Fingerprint(context.Context) (string, error) {
	return "", fmt.Errorf("wrapped: %w", ports.ErrStoreInUse)
}
