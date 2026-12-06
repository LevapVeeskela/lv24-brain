package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func memoryDigestFixture() app.ProposalDigest {
	return app.ProposalDigest{
		GeneratedAt: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		ProjectID:   "demo", ConnectionID: "mem", All: true,
		Counts: app.ProposalDigestCounts{Scanned: 4, Created: 2, Duplicates: 1, NearDuplicates: 1, TooShort: 1},
		Entries: []app.ProposalDigestEntry{
			{Action: app.ProposalActionCreated, Proposal: domain.Proposal{
				ID: "p-near", Kind: domain.ProposalNote, Rule: app.ProposalRuleMemory, Title: "Near",
				NearDuplicateOf: "note-2026-12-01-sync",
			}},
			{Action: app.ProposalActionCreated, Proposal: domain.Proposal{
				ID: "p-plain", Kind: domain.ProposalNote, Rule: app.ProposalRuleMemory, Title: "Plain",
			}},
		},
	}
}

func TestRenderProposalDigestShowsMemoryCountsAndMarker(t *testing.T) {
	text := renderProposalDigest(memoryDigestFixture(), "all")
	for _, want := range []string{
		"duplicates: 1\n", "near duplicates: 1\n", "too short: 1\n",
		"near duplicate of note-2026-12-01-sync (merge instead of promoting)",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("render lacks %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "near duplicate of") != 1 {
		t.Fatalf("marker shown on an unmarked entry:\n%s", text)
	}

	plain := memoryDigestFixture()
	plain.Counts = app.ProposalDigestCounts{Scanned: 1, Created: 1}
	plain.Entries = plain.Entries[1:]
	if text := renderProposalDigest(plain, "all"); strings.Contains(text, "duplicates:") || strings.Contains(text, "too short:") {
		t.Fatalf("zero memory counts are rendered:\n%s", text)
	}
}

func TestJSONProposalDigestCarriesMemoryCountsAndMarker(t *testing.T) {
	data, err := json.Marshal(toJSONProposalDigest(memoryDigestFixture(), "all", false))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Counts    map[string]any   `json:"counts"`
		Proposals []map[string]any `json:"proposals"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Counts["duplicates"] != 1.0 || decoded.Counts["near_duplicates"] != 1.0 || decoded.Counts["too_short"] != 1.0 {
		t.Fatalf("counts = %v", decoded.Counts)
	}
	if len(decoded.Proposals) != 2 || decoded.Proposals[0]["near_duplicate_of"] != "note-2026-12-01-sync" {
		t.Fatalf("proposals = %v", decoded.Proposals)
	}
	if _, ok := decoded.Proposals[1]["near_duplicate_of"]; ok {
		t.Fatalf("unmarked proposal carries the marker: %v", decoded.Proposals[1])
	}

	review := toJSONReviewProposals([]app.ProposalListItem{{ID: "p-near", NearDuplicateOf: "note-2026-12-01-sync"}, {ID: "p-plain"}})
	reviewData, err := json.Marshal(review)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(reviewData), `"near_duplicate_of":"note-2026-12-01-sync"`) != 1 {
		t.Fatalf("review JSON = %s", reviewData)
	}
}
