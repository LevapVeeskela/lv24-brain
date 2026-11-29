package mcpserver

import (
	"strings"
	"testing"
)

// Seam of the 0.29 release: brain_idea and brain_memo writes accept the
// session-start pair as optional arguments (record writes require it).

func TestBrainMemoAddAcceptsOptionalAttribution(t *testing.T) {
	backend := newMemoFake()
	result := toolCall(t, backend, "brain_memo",
		`{"action":"add","project":"alpha","title":"jot","session_id":"ses_01","harness":"opencode"}`)
	row := memoRow(t, result)
	if len(backend.adds) != 1 || backend.adds[0].Harness != "opencode" {
		t.Fatalf("adds = %+v, want harness opencode", backend.adds)
	}
	if row["harness"] != "opencode" {
		t.Fatalf("memo row harness = %v, want opencode", row["harness"])
	}
}

func TestBrainMemoAddWithoutAttributionStillWorks(t *testing.T) {
	backend := newMemoFake()
	memoRow(t, toolCall(t, backend, "brain_memo", `{"action":"add","project":"alpha","title":"jot"}`))
	if len(backend.adds) != 1 || backend.adds[0].Harness != "" {
		t.Fatalf("adds = %+v", backend.adds)
	}
}

func TestBrainIdeaProposeAcceptsOptionalAttribution(t *testing.T) {
	backend := newIdeaProposeFake()
	result := toolCall(t, backend, "brain_idea",
		`{"action":"propose","project":"alpha","title":"Dark theme","session_id":"ses_01","harness":"claude"}`)
	if result["isError"] != false {
		t.Fatalf("propose with attribution = %v", result)
	}
	if len(backend.proposes) != 1 || backend.proposes[0].Title != "Dark theme" {
		t.Fatalf("proposes = %+v", backend.proposes)
	}
}

func TestBrainIdeaAddMapsHarnessToSource(t *testing.T) {
	backend := newIdeaFake()
	result := toolCall(t, backend, "brain_idea",
		`{"action":"add","project":"alpha","title":"x","source":{"type":"session","id":"ses_01"},"session_id":"ses_01","harness":"codex"}`)
	if result["isError"] != false {
		t.Fatalf("add = %v", result)
	}
	if len(backend.adds) != 1 || backend.adds[0].Source == nil || backend.adds[0].Source.Harness != "codex" {
		t.Fatalf("adds = %+v, want source.harness codex", backend.adds)
	}
	// Without a source the harness does not invent one.
	toolCall(t, backend, "brain_idea", `{"action":"add","project":"alpha","title":"y","harness":"codex"}`)
	if len(backend.adds) != 2 || backend.adds[1].Source != nil {
		t.Fatalf("add without source = %+v", backend.adds[1])
	}
}

func TestOptionalAttributionRefusals(t *testing.T) {
	cases := map[string]struct{ tool, args string }{
		"idea long session":     {"brain_idea", `{"action":"propose","title":"x","session_id":"` + strings.Repeat("s", 257) + `"}`},
		"idea long harness":     {"brain_idea", `{"action":"add","title":"x","harness":"` + strings.Repeat("h", 65) + `"}`},
		"idea control harness":  {"brain_idea", `{"action":"add","title":"x","harness":"open\ncode"}`},
		"idea harness mismatch": {"brain_idea", `{"action":"add","title":"x","source":{"type":"manual","harness":"claude"},"harness":"codex"}`},
		"idea read action":      {"brain_idea", `{"action":"list","session_id":"ses_01"}`},
		"idea unknown arg":      {"brain_idea", `{"action":"propose","title":"x","session":"ses_01"}`},
		"memo long session":     {"brain_memo", `{"action":"add","project":"alpha","title":"x","session_id":"` + strings.Repeat("s", 257) + `"}`},
		"memo long harness":     {"brain_memo", `{"action":"add","project":"alpha","title":"x","harness":"` + strings.Repeat("h", 65) + `"}`},
		"memo read action":      {"brain_memo", `{"action":"list","harness":"opencode"}`},
		"memo unknown arg":      {"brain_memo", `{"action":"add","project":"alpha","title":"x","last_harness":"opencode"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var backend Backend
			var writes func() int
			if tc.tool == "brain_memo" {
				fake := newMemoFake()
				backend, writes = fake, fake.writes
			} else {
				fake := newIdeaProposeFake()
				backend, writes = fake, func() int { return len(fake.adds) + len(fake.proposes) }
			}
			result := toolCall(t, backend, tc.tool, tc.args)
			if result["isError"] != true || structured(t, result)["code"] != RefusalInvalidArguments {
				t.Fatalf("%s = %v, want INVALID_ARGUMENTS", tc.args, result)
			}
			if writes() != 0 {
				t.Fatal("a refused call reached the backend")
			}
		})
	}
}

func TestOptionalAttributionIsInTheSchemas(t *testing.T) {
	server := &Server{}
	for _, tl := range []tool{server.ideaTool(), server.memoTool()} {
		props, _ := tl.InputSchema["properties"].(map[string]any)
		for _, key := range []string{"session_id", "harness"} {
			if _, ok := props[key]; !ok {
				t.Fatalf("%s schema has no %s", tl.Name, key)
			}
		}
		required, _ := tl.InputSchema["required"].([]string)
		for _, key := range required {
			if key == "session_id" || key == "harness" {
				t.Fatalf("%s requires %s; it is optional in 0.29", tl.Name, key)
			}
		}
	}
}
