package recipes

import (
	"slices"
	"testing"
)

func TestRegistryBuildsFromTheTable(t *testing.T) {
	reg := Registry()
	for _, recipe := range reg.List() {
		if recipe.Info().Summary == "" {
			t.Errorf("recipe %s has no summary", recipe.Name())
		}
	}
}

func TestRegistryHoldsTheWP3RecipesOnce(t *testing.T) {
	// Arrange
	want := []string{decisionRationaleName, attemptDiagnosisName, preferencePairsName, retrievalTripletsName}

	// Act
	names := Registry().Names()
	mu.Lock()
	counts := map[string]int{}
	for _, r := range all {
		counts[r.Name()]++
	}
	mu.Unlock()

	// Assert
	for _, name := range want {
		if !slices.Contains(names, name) || counts[name] != 1 {
			t.Errorf("recipe %s registered %d times (names %v)", name, counts[name], names)
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(want)))) != len(want) {
		t.Error("recipe names are not distinct")
	}
}

func TestRegistryWithRetrievalQueriesReplacesTheRecipe(t *testing.T) {
	reg := RegistryWithRetrievalQueries([]RetrievalQuery{{Project: "alpha", Query: "q", Expected: []string{"x"}}})
	r, err := reg.Get(retrievalTripletsName)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.(retrievalTriplets); len(got.queries) != 1 {
		t.Errorf("queries = %d, want 1", len(got.queries))
	}
	if len(reg.Names()) != len(Registry().Names()) {
		t.Error("the registry lost a recipe")
	}
}
