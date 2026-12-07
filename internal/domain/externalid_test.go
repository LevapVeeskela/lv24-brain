package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOriginSystemOf(t *testing.T) {
	cases := []struct {
		name, connection, id, want string
	}{
		{"connection id wins", "github-main", "engram:abc", "github-main"},
		{"slug prefix", "", "engram:abc", "engram"},
		{"engram local", "", "engram:local-3", "engram"},
		{"url is not a system", "", "https://example.test/x", UnknownOriginSystem},
		{"plain id", "", "abc123", UnknownOriginSystem},
		{"uppercase prefix", "", "Engram:abc", UnknownOriginSystem},
		{"empty rest", "", "engram:", UnknownOriginSystem},
		{"empty id", "", "", UnknownOriginSystem},
		{"dotted prefix", "", "a.b:c", UnknownOriginSystem},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OriginSystemOf(tc.connection, tc.id); got != tc.want {
				t.Fatalf("OriginSystemOf(%q, %q) = %q, want %q", tc.connection, tc.id, got, tc.want)
			}
		})
	}
}

func TestSourceRefOrigins(t *testing.T) {
	seen := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	source := SourceRef{
		ExternalID: "engram:abc",
		ObservedAt: seen.Add(500 * time.Millisecond),
		ExternalIDs: []ExternalOrigin{
			{System: "chroma", ID: "c-1", FirstSeen: seen},
			{System: "engram", ID: "engram:abc"},
		},
	}

	got := source.Origins()

	want := []ExternalOrigin{
		{System: "engram", ID: "engram:abc", FirstSeen: seen},
		{System: "chroma", ID: "c-1", FirstSeen: seen},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Origins = %+v, want %+v", got, want)
	}
	if origins := (SourceRef{ProposalID: "proposal-1"}).Origins(); origins != nil {
		t.Fatalf("Origins without external ids = %+v, want nil", origins)
	}
}

func TestSourceRefValidateExternalOrigins(t *testing.T) {
	seen := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	valid := SourceRef{ExternalID: "engram:abc", ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "c-1", FirstSeen: seen}}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid source: %v", err)
	}
	if err := (SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "c-1"}}}).Validate(); err != nil {
		t.Fatalf("list-only source: %v", err)
	}
	tooMany := make([]ExternalOrigin, MaxExternalOrigins+1)
	for i := range tooMany {
		tooMany[i] = ExternalOrigin{System: "chroma", ID: fmt.Sprintf("c-%d", i)}
	}
	cases := []struct {
		name   string
		source SourceRef
		field  string
	}{
		{"bad system", SourceRef{ExternalIDs: []ExternalOrigin{{System: "Chroma", ID: "x"}}}, "source.externalIds[0].system"},
		{"empty id", SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma"}}}, "source.externalIds[0].id"},
		{"multi-line id", SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "a\nb"}}}, "source.externalIds[0].id"},
		{"long id", SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma", ID: strings.Repeat("x", 1025)}}}, "source.externalIds[0].id"},
		{"bad utf8", SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "\xff"}}}, "source.externalIds[0].id"},
		{"fractional first seen", SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "x", FirstSeen: seen.Add(time.Millisecond)}}}, "source.externalIds[0].firstSeen"},
		{"non-utc first seen", SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "x", FirstSeen: seen.In(time.FixedZone("x", 3600))}}}, "source.externalIds[0].firstSeen"},
		{"duplicate entry", SourceRef{ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "x"}, {System: "chroma", ID: "x"}}}, "source.externalIds[1]"},
		{"repeats primary", SourceRef{ExternalID: "engram:abc", ExternalIDs: []ExternalOrigin{{System: "engram", ID: "engram:abc"}}}, "source.externalIds[0]"},
		{"too many", SourceRef{ExternalIDs: tooMany}, "source.externalIds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.source.Validate()
			var validation *ValidationError
			if !errors.As(err, &validation) || validation.Field != tc.field {
				t.Fatalf("Validate error = %v, want field %s", err, tc.field)
			}
		})
	}
}

func TestSourceRefExternalIDsJSON(t *testing.T) {
	seen := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	source := SourceRef{ExternalID: "engram:abc", ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "c-1", FirstSeen: seen}, {System: "qdrant", ID: "q-1"}}}

	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	var back SourceRef
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}

	want := `{"externalId":"engram:abc","externalIds":[{"system":"chroma","id":"c-1","firstSeen":"2026-12-01T10:00:00Z"},{"system":"qdrant","id":"q-1"}]}`
	if string(raw) != want {
		t.Fatalf("json = %s, want %s", raw, want)
	}
	if !reflect.DeepEqual(back, source) {
		t.Fatalf("round trip = %+v, want %+v", back, source)
	}
	plain, _ := json.Marshal(SourceRef{ExternalID: "x"})
	if strings.Contains(string(plain), "externalIds") {
		t.Fatalf("empty list must be omitted: %s", plain)
	}
}

func TestMergeOriginsUnion(t *testing.T) {
	early := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	late := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	survivor := &SourceRef{ExternalID: "engram:a", ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "c-1", FirstSeen: late}}}
	second := &SourceRef{ConnectionID: "github", ExternalID: "42", ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "c-1", FirstSeen: early}}}
	third := &SourceRef{ExternalID: "engram:a", ExternalIDs: []ExternalOrigin{{System: "qdrant", ID: "q-1", FirstSeen: late.Add(time.Second + 300*time.Millisecond)}, {System: "github", ID: "42"}}}

	merged, changed, err := MergeOrigins(survivor, nil, second, third)

	if err != nil || !changed {
		t.Fatalf("MergeOrigins changed=%v err=%v", changed, err)
	}
	want := []ExternalOrigin{
		{System: "chroma", ID: "c-1", FirstSeen: early},
		{System: "github", ID: "42"},
		{System: "qdrant", ID: "q-1", FirstSeen: late.Add(time.Second)},
	}
	if merged.ExternalID != "engram:a" || !reflect.DeepEqual(merged.ExternalIDs, want) {
		t.Fatalf("merged = %+v, want primary engram:a and %+v", merged, want)
	}
	if err := merged.Validate(); err != nil {
		t.Fatalf("merged source invalid: %v", err)
	}
	if survivor.ExternalIDs[0].FirstSeen != late {
		t.Fatalf("MergeOrigins mutated the survivor: %+v", survivor)
	}
}

func TestMergeOriginsNoChange(t *testing.T) {
	survivor := &SourceRef{ExternalID: "engram:a"}

	for _, others := range [][]*SourceRef{nil, {nil}, {{ProposalID: "proposal-1"}}, {{ExternalID: "engram:a"}}} {
		merged, changed, err := MergeOrigins(survivor, others...)
		if err != nil || changed || merged != survivor {
			t.Fatalf("MergeOrigins(%v) = %+v changed=%v err=%v, want survivor unchanged", others, merged, changed, err)
		}
	}
	merged, changed, err := MergeOrigins(nil, nil)
	if err != nil || changed || merged != nil {
		t.Fatalf("nil merge = %+v changed=%v err=%v", merged, changed, err)
	}
}

func TestMergeOriginsCreatesSource(t *testing.T) {
	seen := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		other SourceRef
		want  SourceRef
	}{
		{
			name:  "derived prefix",
			other: SourceRef{ExternalID: "engram:a", ObservedAt: seen, ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "c"}}},
			want:  SourceRef{ExternalID: "engram:a", ObservedAt: seen, ExternalIDs: []ExternalOrigin{{System: "chroma", ID: "c"}}},
		},
		{
			name:  "connection system",
			other: SourceRef{ExternalIDs: []ExternalOrigin{{System: "github", ID: "42", FirstSeen: seen}}},
			want:  SourceRef{ConnectionID: "github", ExternalID: "42", ObservedAt: seen},
		},
		{
			name:  "unknown system with slug prefix stays listed",
			other: SourceRef{ExternalIDs: []ExternalOrigin{{System: UnknownOriginSystem, ID: "foo:bar"}}},
			want:  SourceRef{ExternalIDs: []ExternalOrigin{{System: UnknownOriginSystem, ID: "foo:bar"}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			other := tc.other
			merged, changed, err := MergeOrigins(nil, &other)
			if err != nil || !changed {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
			if !reflect.DeepEqual(*merged, tc.want) {
				t.Fatalf("merged = %+v, want %+v", *merged, tc.want)
			}
			if !reflect.DeepEqual(merged.Origins(), tc.other.Origins()) {
				t.Fatalf("origins = %+v, want %+v", merged.Origins(), tc.other.Origins())
			}
		})
	}
}

func TestMergeOriginsCap(t *testing.T) {
	survivor := &SourceRef{ExternalID: "engram:a"}
	other := &SourceRef{}
	for i := 0; i < MaxExternalOrigins+1; i++ {
		other.ExternalIDs = append(other.ExternalIDs, ExternalOrigin{System: "chroma", ID: fmt.Sprintf("c-%d", i)})
	}

	merged, changed, err := MergeOrigins(survivor, other)

	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != "source.externalIds" || changed || merged != survivor {
		t.Fatalf("over-cap merge = %+v changed=%v err=%v, want refusal", merged, changed, err)
	}
	other.ExternalIDs = other.ExternalIDs[:MaxExternalOrigins]
	if _, _, err := MergeOrigins(survivor, other); err != nil {
		t.Fatalf("merge at the cap: %v", err)
	}
}
