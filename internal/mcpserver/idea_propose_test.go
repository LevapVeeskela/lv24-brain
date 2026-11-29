package mcpserver

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ideaProposeFake adds the optional IdeaProposer capability to ideaFake.
type ideaProposeFake struct {
	*ideaFake
	proposes []IdeaProposeInput
}

func newIdeaProposeFake() *ideaProposeFake {
	return &ideaProposeFake{ideaFake: newIdeaFake()}
}

func (f *ideaProposeFake) ProposeIdea(_ context.Context, in IdeaProposeInput) (IdeaProposal, error) {
	f.proposes = append(f.proposes, in)
	return IdeaProposal{Proposal: domain.Proposal{
		ID: "proposal-agent-0123456789ab", ProjectID: in.ProjectID, Kind: domain.ProposalIdea,
		Title: in.Title, Status: domain.ProposalPending, ConnectionID: domain.IdeaProposalConnectionID,
		Sections: []domain.ProposalSection{{Heading: "Title", Body: in.Title}, {Heading: "Due", Body: in.Due}},
	}}, nil
}

func TestBrainIdeaProposeCreatesProposalNotIdea(t *testing.T) {
	backend := newIdeaProposeFake()
	result := toolCall(t, backend, "brain_idea",
		`{"action":"propose","project":"alpha","title":"  Dark theme  ","due":"2026-12-03","priority":"high","body":"why"}`)
	if result["isError"] != false {
		t.Fatalf("propose = %v", result)
	}
	if len(backend.adds) != 0 {
		t.Fatalf("propose added an idea: %+v", backend.adds)
	}
	if len(backend.proposes) != 1 {
		t.Fatalf("proposes = %+v", backend.proposes)
	}
	got := backend.proposes[0]
	if got.ProjectID != "alpha" || got.Title != "Dark theme" || got.Due != "2026-12-03" || got.Priority != "high" || got.Body != "why" {
		t.Fatalf("propose input = %+v", got)
	}
	obj := structured(t, result)
	proposal, _ := obj["proposal"].(map[string]any)
	if proposal["id"] != "proposal-agent-0123456789ab" || proposal["kind"] != "idea" || proposal["status"] != "pending" {
		t.Fatalf("proposal = %v", obj)
	}
	if _, hasIdea := obj["idea"]; hasIdea {
		t.Fatalf("propose returned an idea row: %v", obj)
	}
}

func TestBrainIdeaProposeIsAWriteAction(t *testing.T) {
	if !slices.Contains(ideaWriteActions, "propose") || !slices.Contains(ideaActions, "propose") {
		t.Fatalf("propose is not a listed write action: %v", ideaWriteActions)
	}
	backend := newIdeaProposeFake()
	result := policyCall(t, backend, Policy{ReadOnly: true}, "brain_idea", `{"action":"propose","title":"x"}`)
	if result["isError"] != true || structured(t, result)["code"] != RefusalUnsupported {
		t.Fatalf("read-only propose = %v", result)
	}
	if len(backend.proposes) != 0 {
		t.Fatal("a read-only propose reached the backend")
	}
}

func TestBrainIdeaProposeRefusesInvalidSections(t *testing.T) {
	backend := newIdeaProposeFake()
	for name, args := range map[string]string{
		"missing title": `{"action":"propose"}`,
		"blank title":   `{"action":"propose","title":"   "}`,
		"long title":    `{"action":"propose","title":"` + strings.Repeat("x", domain.MaxIdeaTitleChars+1) + `"}`,
		"bad priority":  `{"action":"propose","title":"x","priority":"urgent"}`,
		"bad due":       `{"action":"propose","title":"x","due":"someday maybe"}`,
		"due on add":    `{"action":"add","title":"x","due":"tomorrow"}`,
		"status":        `{"action":"propose","title":"x","status":"done"}`,
		"tags":          `{"action":"propose","title":"x","tags":["a"]}`,
		"due_date":      `{"action":"propose","title":"x","due_date":"2026-12-03"}`,
		"source":        `{"action":"propose","title":"x","source":{"type":"manual"}}`,
		"id":            `{"action":"propose","id":"idea-alpha-1","title":"x"}`,
		"wide title":    `{"action":"propose","title":"` + strings.Repeat("界", 180) + `"}`,
		"all":           `{"action":"propose","title":"x","all":true}`,
		"statuses":      `{"action":"propose","title":"x","statuses":["open"]}`,
		"query":         `{"action":"propose","title":"x","query":"q"}`,
		"limit":         `{"action":"propose","title":"x","limit":5}`,
		"max":           `{"action":"propose","title":"x","max":3}`,
		"scope":         `{"action":"propose","title":"x","scope":"all"}`,
		"due_before":    `{"action":"propose","title":"x","due_before":"2026-12-01T00:00:00Z"}`,
		"due_after":     `{"action":"propose","title":"x","due_after":"2026-12-01T00:00:00Z"}`,
		"remind":        `{"action":"propose","title":"x","remind_before_minutes":10}`,
		"note":          `{"action":"propose","title":"x","note":"n"}`,
		"clear":         `{"action":"propose","title":"x","clear":["due"]}`,
		"parse_due":     `{"action":"propose","title":"x","parse_due":true}`,
		"until":         `{"action":"propose","title":"x","until":"tomorrow"}`,
		"expected":      `{"action":"propose","title":"x","expected_updated_at":"2026-11-26T10:00:00Z"}`,
	} {
		result := toolCall(t, backend, "brain_idea", args)
		if result["isError"] != true || structured(t, result)["code"] != RefusalInvalidArguments {
			t.Fatalf("%s = %v, want INVALID_ARGUMENTS", name, result)
		}
	}
	if len(backend.proposes)+len(backend.adds) != 0 {
		t.Fatalf("a refused propose reached the backend: %+v", backend.proposes)
	}
}

func TestBrainIdeaProposeRespectsTheWriteScope(t *testing.T) {
	backend := newIdeaProposeFake()
	policy := Policy{RestrictWrites: true, DefaultProject: "alpha"}
	if got := policyCall(t, backend, policy, "brain_idea", `{"action":"propose","title":"own"}`); got["isError"] != false {
		t.Fatalf("propose in the default project = %v", got)
	}
	if len(backend.proposes) != 1 || backend.proposes[0].ProjectID != "alpha" {
		t.Fatalf("proposes = %+v, want the agent's project", backend.proposes)
	}
	refused := policyCall(t, backend, policy, "brain_idea", `{"action":"propose","project":"beta","title":"elsewhere"}`)
	if refused["isError"] != true || structured(t, refused)["code"] != RefusalUnsupported {
		t.Fatalf("propose outside the default project = %v", refused)
	}
	restricted := Policy{Projects: []string{"alpha"}, DefaultProject: "beta", RestrictWrites: true}
	if got := policyCall(t, backend, restricted, "brain_idea", `{"action":"propose","title":"omitted"}`); got["isError"] != true {
		t.Fatalf("propose outside the allowlist = %v", got)
	}
	if len(backend.proposes) != 1 {
		t.Fatalf("refused proposes reached the backend: %+v", backend.proposes)
	}
}

func TestBrainIdeaProposeNeedsTheCapability(t *testing.T) {
	backend := newIdeaFake()
	result := toolCall(t, backend, "brain_idea", `{"action":"propose","title":"x"}`)
	if result["isError"] != true || structured(t, result)["code"] != RefusalUnsupported {
		t.Fatalf("propose without the capability = %v", result)
	}
}
