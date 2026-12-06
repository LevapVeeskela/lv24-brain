package templates

import (
	"strings"
	"testing"
)

func TestEmbeddedTemplates(t *testing.T) {
	for _, name := range []string{"state.md", "decision.md", "attempt.md", "handoff.md", "AGENTS.md"} {
		raw, err := FS.ReadFile(name)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", name, err)
		}
		if !strings.Contains(string(raw), "{{") {
			t.Fatalf("%s has no template placeholders", name)
		}
	}
}

// The agent working agreement carries the reflection lines of spec S2 §5 step 2
// (reflect before the final message, report lesson feedback, both with the
// session pair) and the rule that a person, never the agent, reviews takeaways.
func TestAgentsTemplateAsksForReflection(t *testing.T) {
	raw, err := FS.ReadFile("AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{
		"Before the final message, reflect once: call `brain_reflect` with action `prepare`, then `submit`, passing `session_id` and `harness`",
		"`brain reflect prepare --session \"<id>\" --harness \"<h>\"`, then `brain reflect submit --file - --session \"<id>\" --harness \"<h>\"`",
		"report it with `brain_reflect` action `feedback` (CLI: `brain reflect feedback <takeaway-id> --helpful|--unhelpful --session \"<id>\" --harness \"<h>\"`)",
		"Never accept, reject, retire or promote takeaways yourself; a person reviews them.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("AGENTS.md template lacks %q", want)
		}
	}
}
