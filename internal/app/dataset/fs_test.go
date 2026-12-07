package dataset_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/datasetdir"
	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// treeDigest hashes every path, mode and content under root.
func treeDigest(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%v\x00%d\x00", filepath.ToSlash(rel), info.Mode(), info.ModTime().UnixNano())
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			h.Write(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func seedDataDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	store, err := fsstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.PutProject(ctx, project("alpha")); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		d := decision("alpha", "", fmt.Sprintf("Decision %d %s", i, phrase(uint64(i), 3)), phrase(uint64(i)+100, 12), domain.DecisionAccepted)
		if _, err := store.AppendDecision(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestBuildIsReadOnlyAndInspectVerifies(t *testing.T) {
	// Arrange
	dataDir := seedDataDir(t)
	before := treeDigest(t, dataDir)
	store, err := fsstore.OpenExisting(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(t.TempDir(), "out", "ds")
	if err := datasetdir.CheckOutside(dataDir, outDir); err != nil {
		t.Fatal(err)
	}
	out, err := datasetdir.Create(outDir)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	res, err := dataset.Build(context.Background(), store, registry(t, rationale), out,
		dataset.BuildOptions{Recipe: rationale.Name(), Consent: dataset.AllowProjects("project-registry", "alpha"), ValidationPercent: 50})
	if err != nil {
		t.Fatal(err)
	}
	inspected, inspectErr := dataset.Inspect(context.Background(), datasetdir.Open(outDir), dataset.InspectOptions{Samples: 2})

	// Assert
	if after := treeDigest(t, dataDir); after != before {
		t.Fatal("building a dataset changed the data directory")
	}
	if res.Manifest.Counts.Examples != 6 || res.Manifest.SourceRevision == "" {
		t.Fatalf("counts %+v revision %q", res.Manifest.Counts, res.Manifest.SourceRevision)
	}
	if inspectErr != nil || !inspected.OK() {
		t.Fatalf("inspect: %v %+v", inspectErr, inspected.Findings)
	}
	if inspected.Train+inspected.Validation != 6 || len(inspected.Samples) != 2 {
		t.Fatalf("inspect counts %d+%d samples %d", inspected.Train, inspected.Validation, len(inspected.Samples))
	}
	leftovers, _ := filepath.Glob(filepath.Join(outDir, "data", ".*tmp*"))
	if len(leftovers) > 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
}

func TestInspectDetectsTampering(t *testing.T) {
	tests := []struct {
		name    string
		tamper  func(dir string) error
		problem string
	}{
		{"edited line", func(dir string) error {
			p := filepath.Join(dir, "data", "train.jsonl")
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			data[10] ^= 1
			return os.WriteFile(p, data, 0o644)
		}, dataset.ProblemModified},
		{"appended line", func(dir string) error {
			f, err := os.OpenFile(filepath.Join(dir, "data", "train.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = f.WriteString(`{"messages":[],"meta":{}}` + "\n")
			return err
		}, dataset.ProblemCount},
		{"edited card", func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "DATASET_CARD.md"), []byte("# changed\n"), 0o644)
		}, dataset.ProblemModified},
		{"deleted file", func(dir string) error {
			return os.Remove(filepath.Join(dir, "scrub-report.json"))
		}, dataset.ProblemMissing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			outDir := filepath.Join(t.TempDir(), "ds")
			out, err := datasetdir.Create(outDir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := dataset.Build(context.Background(), corpus(), registry(t, rationale), out,
				dataset.BuildOptions{Recipe: rationale.Name(), Consent: allowAll()}); err != nil {
				t.Fatal(err)
			}
			if err := tt.tamper(outDir); err != nil {
				t.Fatal(err)
			}

			// Act
			res, err := dataset.Inspect(context.Background(), datasetdir.Open(outDir), dataset.InspectOptions{})

			// Assert
			if !errors.Is(err, dataset.ErrIntegrity) {
				t.Fatalf("err = %v", err)
			}
			found := false
			for _, f := range res.Findings {
				found = found || f.Problem == tt.problem
			}
			if !found {
				t.Fatalf("findings = %+v, want %s", res.Findings, tt.problem)
			}
		})
	}
}

func TestInspectDetectsGroupLeak(t *testing.T) {
	// Arrange: move one validation line's group into train by copying it.
	out := newMemDir()
	if _, err := dataset.Build(context.Background(), corpus(), registry(t, rationale), out,
		dataset.BuildOptions{Recipe: rationale.Name(), Consent: allowAll(), ValidationPercent: 50}); err != nil {
		t.Fatal(err)
	}
	valid := lines(t, out.files[dataset.PathValidation])
	if len(valid) == 0 {
		t.Fatal("no validation lines")
	}
	validation := string(out.files[dataset.PathValidation])
	firstLine, _, _ := strings.Cut(validation, "\n")
	firstLine += "\n"
	out.files[dataset.PathTrain] = append(out.files[dataset.PathTrain], firstLine...)

	// Act
	res, err := dataset.Inspect(context.Background(), out, dataset.InspectOptions{})

	// Assert
	leak := false
	for _, f := range res.Findings {
		leak = leak || f.Problem == dataset.ProblemLeak
	}
	if !errors.Is(err, dataset.ErrIntegrity) || !leak {
		t.Fatalf("findings = %+v", res.Findings)
	}
}

func TestInspectWithoutManifest(t *testing.T) {
	_, err := dataset.Inspect(context.Background(), newMemDir(), dataset.InspectOptions{})
	if !errors.Is(err, dataset.ErrIntegrity) {
		t.Fatalf("err = %v", err)
	}
}
