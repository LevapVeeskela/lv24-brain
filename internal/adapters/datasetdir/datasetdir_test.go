package datasetdir_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/datasetdir"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
)

// link makes a directory link (a junction on Windows) or skips the test.
func link(t *testing.T, target, name string) {
	t.Helper()
	var err error
	if runtime.GOOS == "windows" {
		err = exec.Command("cmd", "/c", "mklink", "/J", name, target).Run()
	} else {
		err = os.Symlink(target, name)
	}
	if err != nil {
		t.Skipf("cannot create a directory link: %v", err)
	}
}

func dataDir(t *testing.T) (root, data string) {
	t.Helper()
	root = t.TempDir()
	data = filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(data, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, data
}

func TestCheckOutside(t *testing.T) {
	root, data := dataDir(t)
	tests := []struct {
		name   string
		out    string
		inside bool
	}{
		{"the data dir", data, true},
		{"a new dir inside", filepath.Join(data, "sub", "export"), true},
		{"dot-dot back inside", filepath.Join(root, "other", "..", "data", "x"), true},
		{"prefix sibling", filepath.Join(root, "data-export"), false},
		{"unrelated", filepath.Join(root, "other", "export"), false},
		{"the parent", root, false},
	}
	if runtime.GOOS == "windows" {
		tests = append(tests,
			struct {
				name   string
				out    string
				inside bool
			}{"upper case", strings.ToUpper(data) + `\X`, true},
			struct {
				name   string
				out    string
				inside bool
			}{"extended-length prefix", `\\?\` + data + `\x`, true},
		)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := datasetdir.CheckOutside(data, tt.out)
			if got := errors.Is(err, datasetdir.ErrInsideDataDir); got != tt.inside {
				t.Fatalf("inside = %v (err %v), want %v", got, err, tt.inside)
			}
		})
	}
}

func TestCheckOutsideSeesThroughLinks(t *testing.T) {
	root, data := dataDir(t)
	alias := filepath.Join(root, "alias")
	link(t, data, alias)
	for _, out := range []string{alias, filepath.Join(alias, "export"), filepath.Join(alias, "sub", "new")} {
		if err := datasetdir.CheckOutside(data, out); !errors.Is(err, datasetdir.ErrInsideDataDir) {
			t.Fatalf("%s: err = %v", out, err)
		}
	}
	// The data dir itself reached through a link.
	if err := datasetdir.CheckOutside(alias, filepath.Join(data, "x")); !errors.Is(err, datasetdir.ErrInsideDataDir) {
		t.Fatalf("aliased data dir: err = %v", err)
	}
}

func write(t *testing.T, d *datasetdir.Dir, name, body string) {
	t.Helper()
	w, err := d.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func staged(t *testing.T, root string) []string {
	t.Helper()
	m, err := filepath.Glob(root + ".tmp-*")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAbortLeavesNothingAndRerunWorks(t *testing.T) {
	// Arrange
	root := filepath.Join(t.TempDir(), "export")
	d, err := datasetdir.Create(root)
	if err != nil {
		t.Fatal(err)
	}
	write(t, d, "data/train.jsonl", "first\n")
	half, err := d.Create("data/validation.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(half, "half a li")

	// Act
	if err := half.(dataset.FileAborter).Abort(); err != nil {
		t.Fatal(err)
	}
	if err := d.Abort(); err != nil {
		t.Fatal(err)
	}

	// Assert
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) || len(staged(t, root)) != 0 {
		t.Fatalf("abort left files: stat %v, staged %v", err, staged(t, root))
	}
	again, err := datasetdir.Create(root)
	if err != nil {
		t.Fatal(err)
	}
	write(t, again, "data/train.jsonl", "second\n")
	if err := again.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "data", "train.jsonl"))
	if err != nil || string(got) != "second\n" || len(staged(t, root)) != 0 {
		t.Fatalf("rerun: %q %v", got, err)
	}
}

func TestAbortedFileIsNotPublished(t *testing.T) {
	root := filepath.Join(t.TempDir(), "export")
	d, err := datasetdir.Create(root)
	if err != nil {
		t.Fatal(err)
	}
	w, err := d.Create("data/train.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, "partial")
	if err := w.(dataset.FileAborter).Abort(); err != nil {
		t.Fatal(err)
	}
	if err := d.Commit(); err != nil {
		t.Fatal(err)
	}
	names, err := datasetdir.Open(root).List("data")
	if err != nil || len(names) != 0 {
		t.Fatalf("names = %v, err %v", names, err)
	}
}

func TestCreateRefusesNonEmptyAndBadNames(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := datasetdir.Create(root); !errors.Is(err, datasetdir.ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := datasetdir.Create(empty)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Abort()
	for _, name := range []string{"", "../x", "/abs", `a\b`, "c:x", "a/../b", "./a"} {
		if _, err := d.Create(name); err == nil {
			t.Fatalf("name %q was accepted", name)
		}
	}
}

func TestOpenRefusesLinks(t *testing.T) {
	root := filepath.Join(t.TempDir(), "export")
	d, err := datasetdir.Create(root)
	if err != nil {
		t.Fatal(err)
	}
	write(t, d, "data/train.jsonl", "line\n")
	if err := d.Commit(); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.jsonl"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link(t, outside, filepath.Join(root, "data", "linked"))

	r := datasetdir.Open(root)
	if _, err := r.Open("data/linked/secret.jsonl"); !errors.Is(err, datasetdir.ErrLink) {
		t.Fatalf("err = %v", err)
	}
	f, err := r.Open("data/train.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	names, err := r.List("data")
	if err != nil || slices.Contains(names, "data/linked/secret.jsonl") {
		t.Fatalf("list followed the link: %v %v", names, err)
	}
}

func TestInspectReportsUnlistedFiles(t *testing.T) {
	// Arrange
	root := filepath.Join(t.TempDir(), "export")
	d, err := datasetdir.Create(root)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := json.Marshal(dataset.Manifest{Format: dataset.ManifestFormat, FormatVersion: dataset.ManifestVersion})
	if err != nil {
		t.Fatal(err)
	}
	write(t, d, dataset.PathManifest, string(doc))
	write(t, d, "data/extra.jsonl", "{}\n")
	if err := d.Commit(); err != nil {
		t.Fatal(err)
	}

	// Act
	res, err := dataset.Inspect(context.Background(), datasetdir.Open(root), dataset.InspectOptions{})

	// Assert
	if !errors.Is(err, dataset.ErrIntegrity) {
		t.Fatalf("err = %v", err)
	}
	var extra, notListed int
	for _, f := range res.Findings {
		switch f.Problem {
		case dataset.ProblemExtra:
			extra++
			if f.Path != "data/extra.jsonl" {
				t.Fatalf("extra path = %s", f.Path)
			}
		case dataset.ProblemNotListed:
			notListed++
		}
	}
	if extra != 1 || notListed != 4 {
		t.Fatalf("findings = %+v", res.Findings)
	}
}

func TestCreateAndCommitRefuseRegularFile(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "existing.txt")
	const sentinel = "keep-me-intact\n"
	if err := os.WriteFile(filePath, []byte(sentinel), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := datasetdir.Create(filePath); err == nil {
		t.Fatal("Create(regular file) succeeded, want error")
	}
	got, err := os.ReadFile(filePath)
	if err != nil || string(got) != sentinel {
		t.Fatalf("file after Create: %q, err=%v", got, err)
	}

	// Even if root becomes a regular file after Create, Commit refuses without
	// removing or overwriting the file.
	raceTarget := filepath.Join(dir, "race-target")
	d, err := datasetdir.Create(raceTarget)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer func() { _ = d.Abort() }()
	write(t, d, "data/train.jsonl", "{}\n")
	if err := os.WriteFile(raceTarget, []byte(sentinel), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.Commit(); err == nil {
		t.Fatal("Commit over regular file succeeded, want error")
	}
	got, err = os.ReadFile(raceTarget)
	if err != nil || string(got) != sentinel {
		t.Fatalf("file after Commit: %q, err=%v", got, err)
	}
}
