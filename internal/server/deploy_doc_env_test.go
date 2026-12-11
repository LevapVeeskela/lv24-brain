package server

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// docs/deploy.md's environment table against the variables the server reads
// (S4 WP9b): every BRAIN_* name the deployed server reads has a row, and
// every row names a variable the server or Compose reads.

var deployDocVarName = regexp.MustCompile("`(BRAIN_[A-Z0-9_]+)`")

func deployDocVars(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "deploy.md"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		// A row names one or more variables in its first cell.
		cell, _, _ := strings.Cut(strings.TrimPrefix(line, "| "), " |")
		if !strings.HasPrefix(line, "| `BRAIN_") {
			continue
		}
		for _, match := range deployDocVarName.FindAllStringSubmatch(cell, -1) {
			if !slices.Contains(out, match[1]) {
				out = append(out, match[1])
			}
		}
	}
	return out
}

func TestDeployDocEnvironmentTableMatchesTheServer(t *testing.T) {
	// Arrange
	read := serverReadVars(t)
	documented := deployDocVars(t)
	// Assert
	for _, name := range read {
		if notDeployedVars[name] == "" && !slices.Contains(documented, name) {
			t.Errorf("%s is read by the server but has no row in docs/deploy.md", name)
		}
	}
	for _, name := range documented {
		if !slices.Contains(read, name) && !slices.Contains(composeOnlyVars, name) {
			t.Errorf("%s has a row in docs/deploy.md but neither the server nor Compose reads it", name)
		}
	}
}
