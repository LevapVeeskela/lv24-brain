package domain

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The tables of the operator docs against the domain tables (S4 WP9b): the
// capability table of docs/security.md and the settings table of
// docs/deploy.md, row by row.

var backticked = regexp.MustCompile("`([^`]+)`")

// markdownTable returns the rows (cells trimmed) of the table whose header
// line is header, without the header and the separator.
func markdownTable(t *testing.T, path, header string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	start := slices.Index(lines, header)
	if start < 0 {
		t.Fatalf("%s: no table %q", path, header)
	}
	var rows [][]string
	for _, line := range lines[start+2:] {
		if !strings.HasPrefix(line, "|") {
			break
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		rows = append(rows, cells)
	}
	return rows
}

func TestSecurityDocCapabilityTableMatchesTheDomain(t *testing.T) {
	// Arrange
	rows := markdownTable(t, "../../docs/security.md", "| Capability | viewer | member | admin | superadmin | Token scope |")
	roles := []Role{RoleViewer, RoleMember, RoleAdmin, RoleSuperadmin}
	seen := map[Capability]bool{}
	// Act and assert: each row names one capability and states its roles and scope.
	for _, row := range rows {
		var capability Capability
		for _, match := range backticked.FindAllStringSubmatch(row[0], -1) {
			if Capability(match[1]).Valid() {
				capability = Capability(match[1])
			}
		}
		if capability == "" {
			t.Errorf("row %q names no capability", row[0])
			continue
		}
		if seen[capability] {
			t.Errorf("%s: two rows", capability)
		}
		seen[capability] = true
		for i, role := range roles {
			want := map[bool]string{true: "yes", false: "no"}[role.Can(capability)]
			if row[1+i] != want {
				t.Errorf("%s: %s is %q in the doc, %q in the code", capability, role, row[1+i], want)
			}
		}
		// The scope cell starts with the scope; a note may follow.
		if scope, _, _ := strings.Cut(row[5], " "); scope != string(capability.Scope()) {
			t.Errorf("%s: scope %q in the doc, %q in the code", capability, row[5], capability.Scope())
		}
	}
	for _, capability := range AllCapabilities() {
		if !seen[capability] {
			t.Errorf("%s: no row in docs/security.md", capability)
		}
	}
}

var intRange = regexp.MustCompile(`^int (\d+)\.\.(\d+)`)

func TestDeployDocSettingsTableMatchesTheDomain(t *testing.T) {
	// Arrange
	rows := markdownTable(t, "../../docs/deploy.md", "| Key | Type | Default | Applied by |")
	documented := map[string][]string{}
	for _, row := range rows {
		keys := backticked.FindStringSubmatch(row[0])
		if keys == nil {
			t.Fatalf("row %q names no key", row[0])
		}
		documented[keys[1]] = row
	}
	// Act and assert
	for _, def := range SettingDefs() {
		row, ok := documented[def.Key]
		if !ok {
			t.Errorf("%s: no row in docs/deploy.md", def.Key)
			continue
		}
		delete(documented, def.Key)
		checkSettingRow(t, def, row)
	}
	for key := range documented {
		t.Errorf("%s: documented but not a setting", key)
	}
}

func checkSettingRow(t *testing.T, def SettingDef, row []string) {
	t.Helper()
	switch def.Type {
	case SettingBool:
		if row[1] != "bool" {
			t.Errorf("%s: type %q, want bool", def.Key, row[1])
		}
	case SettingInt:
		bounds := intRange.FindStringSubmatch(row[1])
		if bounds == nil || bounds[1] != strconv.Itoa(def.Min) || bounds[2] != strconv.Itoa(def.Max) {
			t.Errorf("%s: type %q, want int %d..%d", def.Key, row[1], def.Min, def.Max)
		}
	case SettingEnum:
		var values []string
		for _, match := range backticked.FindAllStringSubmatch(row[1], -1) {
			values = append(values, match[1])
		}
		if !slices.Equal(values, def.Allowed) {
			t.Errorf("%s: values %v, want %v", def.Key, values, def.Allowed)
		}
	}
	// The default is the last backticked value or the last number of the cell
	// ("`BRAIN_AUDIT_RETENTION`, else 180").
	fields := strings.FieldsFunc(row[2], func(r rune) bool { return r == '`' || r == ',' || r == ' ' })
	if got, want := fields[len(fields)-1], fmt.Sprint(def.Default); got != want {
		t.Errorf("%s: default %q in the doc, %q in the code", def.Key, got, want)
	}
	if storedOnly := strings.HasPrefix(row[3], "stored only"); storedOnly != (def.Consumer == "") {
		t.Errorf("%s: doc says %q, code consumer %q", def.Key, row[3], def.Consumer)
	}
}
