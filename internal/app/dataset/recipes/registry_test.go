package recipes

import "testing"

func TestRegistryBuildsFromTheTable(t *testing.T) {
	reg := Registry()
	for _, recipe := range reg.List() {
		if recipe.Info().Summary == "" {
			t.Errorf("recipe %s has no summary", recipe.Name())
		}
	}
}
