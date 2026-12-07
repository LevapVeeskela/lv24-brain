package dataset_test

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestFormatsMatchTheirSchema(t *testing.T) {
	instruction := domain.DatasetExample{Sources: src("d1"), System: "You decide.", Instruction: "Which cache?", Input: "two options", Output: "the small one"}
	conversation := domain.DatasetExample{Sources: src("d1"), Messages: []domain.DatasetMessage{
		{Role: "system", Content: "You help."}, {Role: "user", Content: "hello there"}, {Role: "assistant", Content: "hello back"}}}
	preference := domain.DatasetExample{Sources: src("d1"), Prompt: "Which cache?", Chosen: "the small one", Rejected: "the big one"}
	triplet := domain.DatasetExample{Sources: append(src("d1"), negativeOf("d2")), Query: "cache eviction", Positive: "evict the coldest", Negatives: []string{"add more disks"}}
	tests := []struct {
		format  domain.DatasetFormat
		shape   domain.DatasetShape
		example domain.DatasetExample
		keys    []string
		check   func(t *testing.T, line map[string]any)
	}{
		{domain.DatasetFormatChat, domain.DatasetShapeInstruction, instruction, []string{"messages", "meta"}, func(t *testing.T, l map[string]any) {
			msgs := l["messages"].([]any)
			roles := []string{}
			for _, m := range msgs {
				mm := m.(map[string]any)
				if !slices.Equal(keys(mm), []string{"content", "role"}) {
					t.Fatalf("message keys %v", keys(mm))
				}
				roles = append(roles, mm["role"].(string))
			}
			if !slices.Equal(roles, []string{"system", "user", "assistant"}) {
				t.Fatalf("roles %v", roles)
			}
			if msgs[1].(map[string]any)["content"] != "Which cache?\n\ntwo options" {
				t.Fatalf("user turn %q", msgs[1])
			}
			for _, k := range []string{"id", "group", "recipe", "language", "tokens"} {
				if metaOf(l)[k] == nil {
					t.Fatalf("meta lacks %s", k)
				}
			}
		}},
		{domain.DatasetFormatChat, domain.DatasetShapeConversation, conversation, []string{"messages", "meta"}, nil},
		{domain.DatasetFormatAlpaca, domain.DatasetShapeInstruction, instruction, []string{"input", "instruction", "output"}, func(t *testing.T, l map[string]any) {
			if l["instruction"] != "You decide.\n\nWhich cache?" {
				t.Fatalf("instruction %q", l["instruction"])
			}
		}},
		{domain.DatasetFormatShareGPT, domain.DatasetShapeConversation, conversation, []string{"conversations"}, func(t *testing.T, l map[string]any) {
			turns := l["conversations"].([]any)
			var from []string
			for _, turn := range turns {
				tm := turn.(map[string]any)
				if !slices.Equal(keys(tm), []string{"from", "value"}) {
					t.Fatalf("turn keys %v", keys(tm))
				}
				from = append(from, tm["from"].(string))
			}
			if !slices.Equal(from, []string{"human", "gpt"}) {
				t.Fatalf("from %v", from)
			}
		}},
		{domain.DatasetFormatShareGPT, domain.DatasetShapeInstruction, instruction, []string{"conversations"}, nil},
		{domain.DatasetFormatDPO, domain.DatasetShapePreference, preference, []string{"chosen", "prompt", "rejected"}, nil},
		{domain.DatasetFormatTriplets, domain.DatasetShapeTriplet, triplet, []string{"negatives", "positive", "query"}, func(t *testing.T, l map[string]any) {
			if len(l["negatives"].([]any)) != 1 {
				t.Fatal("negatives lost")
			}
		}},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/%s", tt.format, tt.shape), func(t *testing.T) {
			// Act
			out, _ := build(t, qualitySource(), listRecipe(tt.shape, tt.example), dataset.BuildOptions{Format: tt.format})

			// Assert
			got := lines(t, out.files[dataset.PathTrain])
			if len(got) != 1 {
				t.Fatalf("lines = %d", len(got))
			}
			if !slices.Equal(keys(got[0]), tt.keys) {
				t.Fatalf("keys = %v, want %v", keys(got[0]), tt.keys)
			}
			if tt.check != nil {
				tt.check(t, got[0])
			}
		})
	}
}

func TestDefaultFormatFollowsTheShape(t *testing.T) {
	preference := domain.DatasetExample{Sources: src("d1"), Prompt: "Which cache?", Chosen: "the small one", Rejected: "the big one"}
	_, res := build(t, qualitySource(), listRecipe(domain.DatasetShapePreference, preference), dataset.BuildOptions{})
	if res.Manifest.OutputFormat != domain.DatasetFormatDPO {
		t.Fatalf("format = %s", res.Manifest.OutputFormat)
	}
}

func TestPlaceholdersAreNotHTMLEscaped(t *testing.T) {
	ex := instr("d1", "Mail alice@example.com?", "write to alice@example.com today")
	out, _ := build(t, qualitySource(), listRecipe(domain.DatasetShapeInstruction, ex), dataset.BuildOptions{})
	if !strings.Contains(string(out.files[dataset.PathTrain]), "<EMAIL_1>") {
		t.Fatalf("train = %s", out.files[dataset.PathTrain])
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out.files[dataset.PathTrain]))), &v); err != nil {
		t.Fatal(err)
	}
}

func TestRegistry(t *testing.T) {
	bad := []dataset.Recipe{
		funcRecipe{name: "Bad Name", shape: domain.DatasetShapeInstruction},
		funcRecipe{name: "no-shape", shape: "table"},
	}
	for _, r := range bad {
		if _, err := dataset.NewRegistry(r); err == nil {
			t.Errorf("recipe %q was registered", r.Name())
		}
	}
	if _, err := dataset.NewRegistry(rationale, rationale); err == nil {
		t.Error("a duplicate name was registered")
	}
	reg := registry(t, rationale, listRecipe(domain.DatasetShapeTriplet))
	if !slices.Equal(reg.Names(), []string{"test-list", "test-rationale"}) {
		t.Fatalf("names = %v", reg.Names())
	}
}

// TestPerformanceSanity builds from a few thousand synthetic records and
// reports the time. The bound is generous: it catches a quadratic slip, not
// a slow machine.
func TestPerformanceSanity(t *testing.T) {
	if testing.Short() {
		t.Skip("performance sanity run")
	}
	// Arrange
	const n = 4000
	s := &fakeSource{projects: []domain.Project{project("alpha"), project("beta")}}
	for i := range n {
		p := []string{"alpha", "beta"}[i%2]
		d := decision(p, fmt.Sprintf("dec-%05d", i), phrase(uint64(i)*3+1, 8), phrase(uint64(i)*3+2, 40), domain.DecisionAccepted)
		d.Provenance.Session = fmt.Sprintf("s-%d", i/10)
		s.decisions = append(s.decisions, d)
	}

	// Act
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	out, res := build(t, s, rationale, dataset.BuildOptions{ValidationPercent: 10, Seed: 42})
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	inspected, err := dataset.Inspect(context.Background(), out, dataset.InspectOptions{})

	// Assert
	total := 0
	for _, data := range out.files {
		total += len(data)
	}
	t.Logf("%d records -> %d examples (%d rejected) in %v; output %d bytes; allocated %d bytes, heap after %d bytes",
		n, res.Manifest.Counts.Examples, res.Manifest.Counts.Rejected, elapsed, total,
		after.TotalAlloc-before.TotalAlloc, after.HeapAlloc)
	if err != nil || inspected.Train+inspected.Validation != res.Manifest.Counts.Examples {
		t.Fatalf("inspect: %v", err)
	}
	if res.Manifest.Counts.Examples < n*9/10 {
		t.Fatalf("too many rejections: %+v", res.Manifest.Counts.RejectedByRule)
	}
	if elapsed > 30*time.Second {
		t.Fatalf("build took %v", elapsed)
	}
}

func negativeOf(id string) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindDecision, ProjectID: "alpha", ID: id, Role: domain.DatasetSourceNegative}
}
