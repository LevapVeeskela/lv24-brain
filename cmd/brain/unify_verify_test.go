package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
)

// verifyCLIFixture is a local brain with one memory-jsonl connection read
// twice, so every check passes.
type verifyCLIFixture struct {
	cfg, dataDir, file string
}

func newVerifyCLIFixture(t *testing.T) verifyCLIFixture {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "brain")
	f := verifyCLIFixture{cfg: filepath.Join(dataDir, "brain.yaml"), dataDir: dataDir, file: filepath.Join(t.TempDir(), "memories.jsonl")}
	var lines strings.Builder
	for index, text := range []string{
		"The release checklist lists the docs site deploy as the last step before tagging.",
		"Sync retries a failed upload three times with a growing pause between attempts.",
	} {
		fmt.Fprintf(&lines, "{\"id\":\"m-%03d\",\"text\":%q}\n", index, text)
	}
	if err := os.WriteFile(f.file, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "--mode", "local", "--data-dir", dataDir},
		{"project", "set", "demo", "--config", f.cfg},
		// The memory digest needs a built search index (its identity map).
		{"index", "--rebuild", "--config", f.cfg},
		{"connection", "add", "memory-jsonl", "--id", "mem", "--project", "demo", "--setting", "paths=" + f.file, "--config", f.cfg},
		{"connection", "run", "mem", "--config", f.cfg},
		{"connection", "run", "mem", "--config", f.cfg},
	} {
		if code, _, errOut := runForTest(t, args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut)
		}
	}
	return f
}

// dirDigest hashes every directory and file under root with its relative
// name, so a new empty directory changes it too.
func dirDigest(t *testing.T, root string) string {
	t.Helper()
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			_, _ = hash.Write([]byte("dir:" + filepath.ToSlash(rel) + "\x00"))
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, _ = hash.Write([]byte("file:" + filepath.ToSlash(rel) + "\x00"))
		_, _ = hash.Write(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// verifyEngramSchema is the observations table of an engram store, enough
// for the engram source.
const verifyEngramSchema = `
CREATE TABLE observations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  sync_id TEXT,
  session_id TEXT NOT NULL,
  type TEXT NOT NULL,
  title TEXT NOT NULL,
  content TEXT NOT NULL,
  project TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  deleted_at TEXT
);`

// newVerifyEngramFixture is a local brain with one engram connection over a
// SQLite store, read twice.
func newVerifyEngramFixture(t *testing.T) verifyCLIFixture {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "brain")
	f := verifyCLIFixture{cfg: filepath.Join(dataDir, "brain.yaml"), dataDir: dataDir, file: filepath.Join(t.TempDir(), "engram.db")}
	db, err := sql.Open("sqlite", f.file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(verifyEngramSchema); err != nil {
		t.Fatal(err)
	}
	for index, content := range []string{
		"The nightly export keeps thirty days of snapshots and drops older ones first.",
		"Search results are ranked by recency when two scores are equal.",
	} {
		if _, err := db.Exec(`INSERT INTO observations (sync_id, session_id, type, title, content, created_at, updated_at)
			VALUES (?, 'ses-1', 'discovery', ?, ?, '2026-11-01 10:00:00', '2026-11-01 10:00:00')`,
			fmt.Sprintf("obs-%d", index), fmt.Sprintf("Observation %d", index), content); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "--mode", "local", "--data-dir", dataDir},
		{"project", "set", "demo", "--config", f.cfg},
		// The memory digest needs a built search index (its identity map).
		{"index", "--rebuild", "--config", f.cfg},
		{"connection", "add", "engram", "--id", "eng", "--project", "demo", "--setting", "path=" + f.file, "--config", f.cfg},
		{"connection", "run", "eng", "--config", f.cfg},
		{"connection", "run", "eng", "--config", f.cfg},
	} {
		if code, _, errOut := runForTest(t, args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut)
		}
	}
	return f
}

func TestUnifyVerifyOverASQLiteStoreLeavesEverythingByteIdentical(t *testing.T) {
	// Arrange
	f := newVerifyEngramFixture(t)
	dataBefore, storeBefore := dirDigest(t, f.dataDir), dirDigest(t, filepath.Dir(f.file))

	// Act
	code, out, errOut := runForTest(t, "unify", "verify", "--source", "eng", "--json", "--config", f.cfg)
	_, fp, _ := runForTest(t, "unify", "verify", "--source", "eng", "--fingerprint", "--json", "--config", f.cfg)
	expected := connectionJSON[app.UnifyVerifyResult](t, fp).Fingerprint
	expectCode, _, _ := runForTest(t, "unify", "verify", "--source", "eng", "--expect-fingerprint", expected, "--config", f.cfg)

	// Assert
	if code != 0 || expectCode != 0 {
		t.Fatalf("exits %d %d: %s %s", code, expectCode, out, errOut)
	}
	if dirDigest(t, f.dataDir) != dataBefore || dirDigest(t, filepath.Dir(f.file)) != storeBefore {
		t.Fatal("unify verify changed the data directory or the SQLite store's directory")
	}
}

func TestUnifyVerifyStoreInUse(t *testing.T) {
	// Arrange
	f := newVerifyEngramFixture(t)
	if err := os.WriteFile(f.file+"-wal", []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	onlyCode, _, onlyErr := runForTest(t, "unify", "verify", "--source", "eng", "--fingerprint", "--config", f.cfg)
	code, out, _ := runForTest(t, "unify", "verify", "--source", "eng", "--expect-fingerprint", strings.Repeat("0", 64), "--config", f.cfg)

	// Assert
	if onlyCode != 1 || !strings.Contains(onlyErr, "store is in use") || strings.Contains(onlyErr, f.file) {
		t.Fatalf("--fingerprint: exit %d: %s", onlyCode, onlyErr)
	}
	if code != 1 || !strings.Contains(out, "fingerprint") || !strings.Contains(out, "is in use") || !strings.Contains(out, "digest_reconciles") {
		t.Fatalf("--expect-fingerprint: exit %d:\n%s", code, out)
	}
}

func TestUnifyVerifyWithEmbeddingsLeavesTheDataDirectoryByteIdentical(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)
	var calls atomic.Int32
	srv := embeddingsServer(t, &calls)
	cfg, err := config.Load(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Embeddings = config.EmbeddingsConfig{Enabled: true, BaseURL: srv.URL + "/v1", Model: "test-embed", Dim: 3}
	if err := config.Save(f.cfg, cfg); err != nil {
		t.Fatal(err)
	}
	before := dirDigest(t, f.dataDir)

	// Act
	code, out, errOut := runForTest(t, "unify", "verify", "--source", "mem", "--json", "--config", f.cfg)

	// Assert
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if dirDigest(t, f.dataDir) != before {
		t.Fatal("unify verify with embeddings on changed the data directory")
	}
	if _, err := os.Stat(filepath.Join(f.dataDir, "index", "vectors.db")); !os.IsNotExist(err) {
		t.Fatalf("the sidecar was created: %v", err)
	}
}

func TestUnifyVerifyPassesAndLeavesTheDataDirectoryByteIdentical(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)
	dataBefore, storeBefore := dirDigest(t, f.dataDir), dirDigest(t, filepath.Dir(f.file))

	// Act
	code, out, errOut := runForTest(t, "unify", "verify", "--source", "mem", "--json", "--config", f.cfg)
	fpCode, fpOut, _ := runForTest(t, "unify", "verify", "--source", "mem", "--fingerprint", "--config", f.cfg)
	textCode, text, _ := runForTest(t, "unify", "verify", "--source", "mem", "--sample", "2", "--config", f.cfg)

	// Assert
	if code != 0 || fpCode != 0 {
		t.Fatalf("exits %d %d: %s", code, fpCode, errOut)
	}
	if dirDigest(t, f.dataDir) != dataBefore || dirDigest(t, filepath.Dir(f.file)) != storeBefore {
		t.Fatal("unify verify changed the data directory or the store")
	}
	result := connectionJSON[app.UnifyVerifyResult](t, out)
	var ids []string
	for _, check := range result.Checks {
		ids = append(ids, check.ID+"="+check.Status)
	}
	if want := []string{"digest_reconciles=pass", "source_count=pass", "last_run_clean=pass"}; !slices.Equal(ids, want) || !result.Passed {
		t.Fatalf("checks = %v, passed = %v", ids, result.Passed)
	}
	if !strings.Contains(fpOut, "fingerprint: ") {
		t.Fatalf("fingerprint output:\n%s", fpOut)
	}
	// No record was promoted, so the sample fails: exit 1 and a text verdict.
	if textCode != 1 || !strings.Contains(text, "sample_matches") || !strings.Contains(text, "result: fail") {
		t.Fatalf("sample: exit %d\n%s", textCode, text)
	}
}

func TestUnifyVerifyJSONShapeIsStable(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)

	// Act
	_, out, _ := runForTest(t, "unify", "verify", "--source", "mem", "--json", "--config", f.cfg)

	// Assert
	var envelope struct {
		Schema int                        `json:"schema"`
		Data   map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil || envelope.Schema != jsonSchemaVersion {
		t.Fatalf("envelope: %v %s", err, out)
	}
	var keys []string
	for key := range envelope.Data {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if want := []string{"checks", "connection", "passed", "project", "provider"}; !slices.Equal(keys, want) {
		t.Fatalf("data keys = %v, want %v", keys, want)
	}
	var checks []map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Data["checks"], &checks); err != nil || len(checks) == 0 {
		t.Fatalf("checks: %v", err)
	}
	for _, check := range checks {
		for _, key := range []string{"id", "status", "detail"} {
			if _, ok := check[key]; !ok {
				t.Fatalf("check lacks %q: %v", key, check)
			}
		}
	}
}

func TestUnifyVerifyFailsWhenTheStoreChanged(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)
	_, fp, _ := runForTest(t, "unify", "verify", "--source", "mem", "--fingerprint", "--json", "--config", f.cfg)
	expected := connectionJSON[app.UnifyVerifyResult](t, fp).Fingerprint
	file, err := os.OpenFile(f.file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(`{"id":"m-009","text":"A memory written after the last run, so the raw zone lacks it."}` + "\n")
	_ = file.Close()

	// Act
	code, out, _ := runForTest(t, "unify", "verify", "--source", "mem", "--expect-fingerprint", expected, "--json", "--config", f.cfg)

	// Assert
	if code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, out)
	}
	result := connectionJSON[app.UnifyVerifyResult](t, out)
	statuses := map[string]string{}
	for _, check := range result.Checks {
		statuses[check.ID] = check.Status
	}
	if statuses[app.VerifySourceCount] != app.VerifyFail || statuses[app.VerifyFingerprint] != app.VerifyFail || result.Passed {
		t.Fatalf("statuses = %v", statuses)
	}
}

func TestUnifyVerifyUsageErrorsExitTwo(t *testing.T) {
	// Arrange
	f := newVerifyCLIFixture(t)
	server, _ := connectionConfig(t, config.ModeServer)
	cases := map[string]struct {
		args []string
		want string
	}{
		"no source":           {[]string{"--config", f.cfg}, "--source <connection> is required"},
		"unknown connection":  {[]string{"--source", "missing", "--config", f.cfg}, `unknown connection "missing"`},
		"unknown project":     {[]string{"--source", "mem", "--project", "nowhere", "--config", f.cfg}, "not a registered project"},
		"fingerprint+sample":  {[]string{"--source", "mem", "--fingerprint", "--sample", "2", "--config", f.cfg}, "runs alone"},
		"bad fingerprint hex": {[]string{"--source", "mem", "--expect-fingerprint", "xyz", "--config", f.cfg}, "64 hex digits"},
		"server mode":         {[]string{"--source", "mem", "--config", server}, "needs local or git mode"},
		"positional argument": {[]string{"mem", "--config", f.cfg}, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			code, _, errOut := runForTest(t, append([]string{"unify", "verify"}, tc.args...)...)

			// Assert
			if code != 2 || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit %d: %s", code, errOut)
			}
		})
	}
}

func TestUnifyHelpListsVerify(t *testing.T) {
	code, out, _ := runForTest(t, "unify", "help")
	if code != 0 || !strings.Contains(out, "brain unify verify --source <connection>") || !strings.Contains(out, "Exit 0 when") {
		t.Fatalf("help: %d %s", code, out)
	}
}
