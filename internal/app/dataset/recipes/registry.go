// Package recipes holds the built-in dataset recipes of spec S6 §4. Each
// recipe lives in its own file and registers itself from an init function:
//
//	func init() { register(decisionRationale{}) }
//
// Adding a recipe is that file and its test; neither this file nor the core
// in internal/app/dataset changes. Registry returns the table.
package recipes

import (
	"fmt"
	"sync"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
)

var (
	mu  sync.Mutex
	all []dataset.Recipe
)

// register adds a built-in recipe. It is called from init functions only.
func register(recipe dataset.Recipe) {
	mu.Lock()
	defer mu.Unlock()
	all = append(all, recipe)
}

// Registry returns a registry of every built-in recipe. A duplicate or
// malformed recipe is a programming error and panics, so a test that calls
// Registry catches it.
func Registry() *dataset.Registry {
	mu.Lock()
	defer mu.Unlock()
	reg, err := dataset.NewRegistry(all...)
	if err != nil {
		panic(fmt.Sprintf("dataset recipes: %v", err))
	}
	return reg
}
