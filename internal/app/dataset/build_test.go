package dataset_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestBuildIsByteIdentical(t *testing.T) {
	// Arrange
	opts := dataset.BuildOptions{Seed: 7, ValidationPercent: 30, EngineVersion: "0.35.0-test", KeepRejected: true}

	// Act
	first, _ := build(t, corpus(), rationale, opts)
	second, _ := build(t, corpus(), rationale, opts)

	// Assert
	if len(first.files) != 6 {
		t.Fatalf("files = %v, want train, validation, rejected, scrub report, card, manifest", first.order)
	}
	for name, data := range first.files {
		if !bytes.Equal(data, second.files[name]) {
			t.Errorf("%s differs between two builds", name)
		}
	}
	if strings.Contains(string(first.files[dataset.PathManifest]), "createdAt") {
		t.Error("manifest carries a creation time nobody injected")
	}
}

func TestBuildCreatedAtIsInjected(t *testing.T) {
	// Arrange
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.FixedZone("x", 3*3600))

	// Act
	_, res := build(t, corpus(), rationale, dataset.BuildOptions{CreatedAt: at})

	// Assert
	if res.Manifest.CreatedAt != "2026-12-07T07:00:00Z" {
		t.Fatalf("createdAt = %q", res.Manifest.CreatedAt)
	}
}

func splitIDs(t *testing.T, out *memDir) (train, validation []string) {
	t.Helper()
	for _, l := range lines(t, out.files[dataset.PathTrain]) {
		train = append(train, metaOf(l)["id"].(string))
	}
	for _, l := range lines(t, out.files[dataset.PathValidation]) {
		validation = append(validation, metaOf(l)["id"].(string))
	}
	return train, validation
}

func TestSeedChangesSplitButNotExamples(t *testing.T) {
	// Arrange
	optsA := dataset.BuildOptions{Seed: 1, ValidationPercent: 50}
	optsB := dataset.BuildOptions{Seed: 2, ValidationPercent: 50}

	// Act
	outA, _ := build(t, corpus(), rationale, optsA)
	outB, _ := build(t, corpus(), rationale, optsB)

	// Assert
	trainA, validA := splitIDs(t, outA)
	trainB, validB := splitIDs(t, outB)
	allA := append(slices.Clone(trainA), validA...)
	allB := append(slices.Clone(trainB), validB...)
	sort.Strings(allA)
	sort.Strings(allB)
	if !slices.Equal(allA, allB) {
		t.Fatal("a different seed changed the set of examples")
	}
	if slices.Equal(trainA, trainB) {
		t.Fatal("a different seed did not change the split")
	}
	if !slices.IsSorted(trainA) || !slices.IsSorted(validA) {
		t.Fatal("data files are not sorted by id")
	}
}

func TestSplitKeepsRelatedExamplesTogether(t *testing.T) {
	// Arrange: decisions share sessions (four per session), topics, and one
	// supersede chain links two records across sessions.
	src := corpus()
	src.decisions[0].Validity.Supersedes = "dec-38"
	chainA := domain.DatasetExampleID("test-rationale", "", []domain.DatasetSourceRef{dataset.RefDecision(src.decisions[0])})
	chainB := domain.DatasetExampleID("test-rationale", "", []domain.DatasetSourceRef{dataset.RefDecision(src.decisions[38])})

	for seed := int64(0); seed < 20; seed++ {
		// Act
		out, res := build(t, src, rationale, dataset.BuildOptions{Seed: seed, ValidationPercent: 50})

		// Assert
		groupSplit := map[string]string{}
		sessionSplit := map[string]string{}
		for _, split := range []string{dataset.PathTrain, dataset.PathValidation} {
			for _, l := range lines(t, out.files[split]) {
				meta := metaOf(l)
				group := meta["group"].(string)
				if prev, ok := groupSplit[group]; ok && prev != split {
					t.Fatalf("seed %d: group %s in both splits", seed, group)
				}
				groupSplit[group] = split
				key := meta["project"].(string) + "/" + sessionOfID(src, meta["id"].(string), res)
				if prev, ok := sessionSplit[key]; ok && prev != split {
					t.Fatalf("seed %d: session %s in both splits", seed, key)
				}
				sessionSplit[key] = split
			}
		}
		train, _ := splitIDs(t, out)
		if slices.Contains(train, chainA) != slices.Contains(train, chainB) {
			t.Fatalf("seed %d: a supersede chain straddles the split", seed)
		}
	}
}

// sessionOfID maps an example id back to the session of its decision.
func sessionOfID(src *fakeSource, id string, _ dataset.Result) string {
	for _, d := range src.decisions {
		ref := dataset.RefDecision(d)
		if domain.DatasetExampleID("test-rationale", "", []domain.DatasetSourceRef{ref}) == id {
			return d.Provenance.Session
		}
	}
	return "?"
}

func TestDryRunWritesNothing(t *testing.T) {
	// Arrange
	reg := registry(t, rationale)

	// Act
	res, err := dataset.Build(context.Background(), corpus(), reg, nil,
		dataset.BuildOptions{Recipe: rationale.Name(), Consent: allowAll(), DryRun: true, ValidationPercent: 10})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !res.Manifest.DryRun || res.Manifest.Counts.Examples != 40 || len(res.Manifest.Files) != 0 {
		t.Fatalf("dry run manifest = %+v", res.Manifest.Counts)
	}
}

func TestBuildWithoutWriterFails(t *testing.T) {
	_, err := dataset.Build(context.Background(), corpus(), registry(t, rationale), nil,
		dataset.BuildOptions{Recipe: rationale.Name(), Consent: allowAll()})
	if !errors.Is(err, dataset.ErrNoWriter) {
		t.Fatalf("err = %v", err)
	}
}

func TestManifestRecordsBuild(t *testing.T) {
	// Arrange
	opts := dataset.BuildOptions{Seed: 3, ValidationPercent: 20, EngineVersion: "0.35.0-test",
		Filter: domain.DatasetFilter{Kinds: []string{"decision"}}}

	// Act
	out, res := build(t, corpus(), rationale, opts)

	// Assert
	m := res.Manifest
	if m.Recipe.Name != "test-rationale" || m.Recipe.Version != 1 || m.OutputFormat != domain.DatasetFormatChat {
		t.Fatalf("recipe = %+v format %s", m.Recipe, m.OutputFormat)
	}
	if m.Counts.Train+m.Counts.Validation != m.Counts.Examples || m.Counts.Examples != 40 {
		t.Fatalf("counts = %+v", m.Counts)
	}
	if m.SourceRevision != "sha256:test" || m.EngineVersion != "0.35.0-test" || m.Seed != 3 {
		t.Fatalf("identity = %q %q %d", m.SourceRevision, m.EngineVersion, m.Seed)
	}
	if !slices.Equal(m.Consent.Projects, []string{"alpha", "beta"}) || m.Consent.Basis != "test" {
		t.Fatalf("consent = %+v", m.Consent)
	}
	paths := make([]string, len(m.Files))
	for i, f := range m.Files {
		paths[i] = f.Path
		if len(f.SHA256) != 64 {
			t.Errorf("%s has no hash", f.Path)
		}
	}
	want := []string{dataset.PathTrain, dataset.PathValidation, dataset.PathScrubReport, dataset.PathCard}
	if !slices.Equal(paths, want) {
		t.Fatalf("files = %v", paths)
	}
	if m.Counts.Tokens.Total == 0 || m.Counts.Languages["en"] != 40 {
		t.Fatalf("tokens %d languages %v", m.Counts.Tokens.Total, m.Counts.Languages)
	}
	if _, ok := out.files[dataset.PathRejected]; ok {
		t.Fatal("rejected.jsonl written without KeepRejected")
	}
	card := string(out.files[dataset.PathCard])
	for _, section := range []string{"## Consent basis", "## Known limits", "## Legal note", "## Labels", "personal names"} {
		if !strings.Contains(card, section) {
			t.Errorf("card lacks %q", section)
		}
	}
}

func TestManifestCarriesNoRecordText(t *testing.T) {
	// Arrange
	src := corpus()
	src.decisions[3].Context = "unmistakable-planted-context-words"

	// Act
	out, _ := build(t, src, rationale, dataset.BuildOptions{})

	// Assert
	for _, name := range []string{dataset.PathManifest, dataset.PathCard, dataset.PathScrubReport} {
		if strings.Contains(string(out.files[name]), "unmistakable-planted") {
			t.Errorf("%s carries record text", name)
		}
	}
}

func TestFormatMismatchIsRefused(t *testing.T) {
	_, err := dataset.Build(context.Background(), corpus(), registry(t, rationale), newMemDir(),
		dataset.BuildOptions{Recipe: rationale.Name(), Consent: allowAll(), Format: domain.DatasetFormatDPO})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownRecipe(t *testing.T) {
	_, err := dataset.Build(context.Background(), corpus(), registry(t, rationale), newMemDir(),
		dataset.BuildOptions{Recipe: "nope", Consent: allowAll()})
	if !errors.Is(err, dataset.ErrUnknownRecipe) || !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestValidationPercentBounds(t *testing.T) {
	for _, pct := range []int{-1, 101} {
		_, err := dataset.Build(context.Background(), corpus(), registry(t, rationale), newMemDir(),
			dataset.BuildOptions{Recipe: rationale.Name(), Consent: allowAll(), ValidationPercent: pct})
		if !errors.Is(err, domain.ErrValidation) {
			t.Errorf("pct %d: err = %v", pct, err)
		}
	}
}
