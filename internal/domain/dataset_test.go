package domain

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestDatasetFormatSupports(t *testing.T) {
	tests := []struct {
		format DatasetFormat
		shapes []DatasetShape
	}{
		{DatasetFormatChat, []DatasetShape{DatasetShapeInstruction, DatasetShapeConversation}},
		{DatasetFormatAlpaca, []DatasetShape{DatasetShapeInstruction}},
		{DatasetFormatShareGPT, []DatasetShape{DatasetShapeInstruction, DatasetShapeConversation}},
		{DatasetFormatDPO, []DatasetShape{DatasetShapePreference}},
		{DatasetFormatTriplets, []DatasetShape{DatasetShapeTriplet}},
	}
	all := []DatasetShape{DatasetShapeInstruction, DatasetShapeConversation, DatasetShapePreference, DatasetShapeTriplet}
	for _, tt := range tests {
		for _, shape := range all {
			if got, want := tt.format.Supports(shape), slices.Contains(tt.shapes, shape); got != want {
				t.Errorf("%s supports %s = %v, want %v", tt.format, shape, got, want)
			}
		}
	}
	if DatasetFormat("csv").Valid() || DatasetFormatsFor(DatasetShapeTriplet)[0] != DatasetFormatTriplets {
		t.Fatal("format lookup is wrong")
	}
}

func TestDatasetExampleIDIsStableAndOrdered(t *testing.T) {
	a := DatasetSourceRef{Kind: "decision", ProjectID: "p", ID: "a"}
	b := DatasetSourceRef{Kind: "decision", ProjectID: "p", ID: "b", Role: DatasetSourceRejected}
	id := DatasetExampleID("r", "", []DatasetSourceRef{a, b})
	if id != DatasetExampleID("r", "", []DatasetSourceRef{a, b}) || len(id) != 32 {
		t.Fatalf("id %q is not stable", id)
	}
	for _, other := range []string{
		DatasetExampleID("r", "", []DatasetSourceRef{b, a}),
		DatasetExampleID("r", "v", []DatasetSourceRef{a, b}),
		DatasetExampleID("q", "", []DatasetSourceRef{a, b}),
		DatasetExampleID("r", "", []DatasetSourceRef{a, {Kind: "decision", ProjectID: "p", ID: "b"}}),
	} {
		if other == id {
			t.Fatal("a different input gave the same id")
		}
	}
}

func TestDatasetSplitFor(t *testing.T) {
	validation := 0
	for i := range 2000 {
		group := "g" + string(rune('a'+i%26)) + time.Duration(i).String()
		split := DatasetSplitFor(9, group, 10)
		if split != DatasetSplitFor(9, group, 10) {
			t.Fatal("split is not deterministic")
		}
		if split == DatasetSplitValidation {
			validation++
		}
	}
	if validation < 120 || validation > 280 {
		t.Fatalf("validation share %d of 2000, want about 200", validation)
	}
	if DatasetSplitFor(1, "x", 0) != DatasetSplitTrain || DatasetSplitFor(1, "x", 100) != DatasetSplitValidation {
		t.Fatal("0 and 100 percent are not absolute")
	}
}

func TestDatasetFilter(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	f := DatasetFilter{Projects: []string{" b", "a", "b", ""}, Kinds: []string{"note"}, Since: at}.Normalized()
	if !slices.Equal(f.Projects, []string{"a", "b"}) || f.Since.Location() != time.UTC {
		t.Fatalf("normalized = %+v", f)
	}
	if !f.WantsKind("note") || f.WantsKind("decision") || !(DatasetFilter{}).WantsKind("session") {
		t.Fatal("WantsKind is wrong")
	}
	if f.InWindow(at.Add(-time.Second)) || !f.InWindow(at) {
		t.Fatal("since must be inclusive")
	}
	until := DatasetFilter{Until: at}
	if until.InWindow(at) || !until.InWindow(at.Add(-time.Second)) {
		t.Fatal("until must be exclusive")
	}
	for _, bad := range []DatasetFilter{{Kinds: []string{"memo"}}, {MinTrust: "x"}, {Since: at, Until: at}} {
		if err := bad.Validate(); !errors.Is(err, ErrValidation) {
			t.Errorf("%+v: err = %v", bad, err)
		}
	}
	if TrustRank("") != 3 || TrustRank(TrustStated) != 2 || TrustRank("bogus") != 1 {
		t.Fatal("trust rank is wrong")
	}
}

func TestDatasetGroupHashIsKeyedBySeed(t *testing.T) {
	a := DatasetGroupHash(7, "session:alpha/ses-1")
	if a != DatasetGroupHash(7, "session:alpha/ses-1") || len(a) != 16 {
		t.Fatalf("hash %q is not stable or not 16 hex chars", a)
	}
	if a == DatasetGroupHash(8, "session:alpha/ses-1") || a == DatasetGroupHash(7, "session:alpha/ses-2") {
		t.Fatal("hash ignores the seed or the group")
	}
}
