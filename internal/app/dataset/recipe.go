package dataset

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ErrUnknownRecipe is returned for a recipe name the registry does not hold.
var ErrUnknownRecipe = fmt.Errorf("%w: unknown dataset recipe", domain.ErrNotFound)

// ErrRecipeContract is the sentinel of every *RecipeError.
var ErrRecipeContract = errors.New("dataset: recipe broke its contract")

// RecipeError reports an example that breaks the recipe contract (wrong
// shape fields, a source outside the snapshot, an id emitted twice, a
// rejected source's text outside Rejected). It is a bug in the recipe, so the
// build stops instead of counting a rejection. The message names the recipe
// and the example index only, never a project or record id: a source outside
// the snapshot may be outside consent. Source carries the offending reference
// for local callers that may show it.
type RecipeError struct {
	Recipe string
	// Index is the zero-based position of the example in the recipe's
	// emission order.
	Index  int
	Reason string
	Source *domain.DatasetSourceRef
}

func (e *RecipeError) Error() string {
	return fmt.Sprintf("%v: %s: example %d: %s", ErrRecipeContract, e.Recipe, e.Index, e.Reason)
}

// Unwrap makes errors.Is(err, ErrRecipeContract) true.
func (e *RecipeError) Unwrap() error { return ErrRecipeContract }

// RecipeInfo describes a recipe for `brain dataset recipes` and the dataset
// card. It is static text: never put record content in it.
type RecipeInfo struct {
	// Summary says what one example is, in one or two sentences.
	Summary string
	// Labels explain the label fields and their meaning, one per line.
	Labels []string
	// Limits are known limits of the recipe, one per line.
	Limits []string
	// Needs names the specs the recipe depends on ("S1", "S2"), or nothing.
	Needs []string
}

// Emit receives one example. It returns an error only when the build must
// stop (a cancelled context, a broken contract).
type Emit func(domain.DatasetExample) error

// Recipe turns a snapshot into examples (spec S6 §4). It must be pure and
// deterministic: the same snapshot gives the same examples in the same order.
// It reads only the snapshot (and Snapshot.SessionEvents); every example
// names its sources, and a pair-only record may appear only with role
// rejected. Scrubbing, quality rules, ids, groups and the split are the
// build's job.
type Recipe interface {
	// Name is the registry key: lowercase words joined by hyphens.
	Name() string
	// Version changes whenever the examples of the same snapshot change.
	Version() int
	// Shape is the shape of every example; it decides the formats.
	Shape() domain.DatasetShape
	Info() RecipeInfo
	Build(ctx context.Context, snap *Snapshot, emit Emit) error
}

var recipeNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Registry is the table of recipes. Adding a recipe is a Register call in
// its own file; the core never changes.
type Registry struct {
	recipes map[string]Recipe
}

// NewRegistry builds a registry holding recipes.
func NewRegistry(recipes ...Recipe) (*Registry, error) {
	r := &Registry{recipes: map[string]Recipe{}}
	for _, recipe := range recipes {
		if err := r.Register(recipe); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Register adds a recipe. A malformed name, an unknown shape, a version
// below one or a name already taken is an error.
func (r *Registry) Register(recipe Recipe) error {
	if recipe == nil {
		return errors.New("dataset: register a nil recipe")
	}
	name := recipe.Name()
	if !recipeNamePattern.MatchString(name) {
		return fmt.Errorf("dataset: recipe name %q must be lowercase words joined by hyphens", name)
	}
	if !recipe.Shape().Valid() {
		return fmt.Errorf("dataset: recipe %s: unknown shape %q", name, recipe.Shape())
	}
	if recipe.Version() < 1 {
		return fmt.Errorf("dataset: recipe %s: version must be at least 1", name)
	}
	if _, taken := r.recipes[name]; taken {
		return fmt.Errorf("dataset: recipe %s is registered twice", name)
	}
	r.recipes[name] = recipe
	return nil
}

// Get returns the recipe named name.
func (r *Registry) Get(name string) (Recipe, error) {
	if r != nil {
		if recipe, ok := r.recipes[strings.TrimSpace(name)]; ok {
			return recipe, nil
		}
	}
	return nil, fmt.Errorf("%w %q (known: %s)", ErrUnknownRecipe, name, strings.Join(r.Names(), ", "))
}

// Names returns the recipe names, sorted.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(r.recipes))
	for name := range r.recipes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// List returns the recipes sorted by name.
func (r *Registry) List() []Recipe {
	names := r.Names()
	out := make([]Recipe, len(names))
	for i, name := range names {
		out[i] = r.recipes[name]
	}
	return out
}
