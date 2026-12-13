package httpapi

import (
	"strings"
	"testing"
	"time"
)

// The server's audit CSV is the console's file (web/console/src/pages/
// admin/audit/lib/csv.test.ts and model/AuditStore.test.ts hold the same
// cases).

func TestCSVCellGuardsFormulasAsTheConsoleDoes(t *testing.T) {
	for _, value := range []string{
		"=SUM(A1:A9)", "+1", "-2", "@cmd", "\tx", "\rx",
		" =1+1", "\u00A0=cmd", "\u200B+1", "\u3000-2", "\uFF1DSUM(A1)", "\uFF0B1", "\uFF0D1", "\uFF20x", " \u200D@x",
	} {
		if got := csvCell(value); got != `"'`+value+`"` {
			t.Errorf("csvCell(%q) = %q", value, got)
		}
	}
	for value, want := range map[string]string{
		"say \"hi\", then\nleave": "\"say \"\"hi\"\", then\nleave\"",
		"plain":                   `"plain"`,
		"a=b":                     `"a=b"`,
		"":                        `""`,
	} {
		if got := csvCell(value); got != want {
			t.Errorf("csvCell(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestAuditCSVDocumentMatchesTheConsoleFile(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	events := []AuditEvent{
		{ID: 2, Revision: 7, Actor: "-bob", Action: "settings.changed", EntityKind: "setting", EntityID: "capture.level",
			Detail: map[string]any{"ip": "=1+1", "B": 1.5, "a_b": []any{"x", true, nil}, "10": "ten", "2": map[string]any{"z": 1, "<": "&"}}, CreatedAt: at},
		{ID: 1, Action: "auth.login.succeeded", CreatedAt: at.Add(123 * time.Millisecond)},
	}
	want := "\uFEFF" +
		`"id","createdAt","actor","action","entityKind","entityId","revision","detail"` + "\r\n" +
		`"2","2026-12-12T10:00:00Z","'-bob","settings.changed","setting","capture.level","7",` +
		`"{""2"":""{\""<\"":\""&\"",\""z\"":1}"",""10"":""ten"",""a_b"":""[\""x\"",true,null]"",""B"":""1.5"",""ip"":""=1+1""}"` + "\r\n" +
		`"1","2026-12-12T10:00:00.123Z","","auth.login.succeeded","","","",""` + "\r\n"
	if got := auditCSVDocument(events, false); got != want {
		t.Fatalf("document =\n%q\nwant\n%q", got, want)
	}
	truncated := auditCSVDocument(events[:1], true)
	if !strings.HasSuffix(truncated, "\"# truncated: more than 5000 events match; narrow the filters for the rest\",\"\",\"\",\"\",\"\",\"\",\"\",\"\"\r\n") {
		t.Fatalf("truncated = %q", truncated)
	}
}

func TestLocaleCompareOrdersAsciiKeysAsTheRootCollation(t *testing.T) {
	keys := []string{"b", "B", "a1", "a_b", "A", "ab", "10", "_x"}
	got := append([]string(nil), keys...)
	sortKeys(got)
	if strings.Join(got, " ") != "_x 10 A a_b a1 ab b B" { // node: [...].sort((a, b) => a.localeCompare(b))
		t.Fatalf("order = %v", got)
	}
}

func sortKeys(keys []string) {
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && localeCompare(keys[j-1], keys[j]) > 0; j-- {
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
}
