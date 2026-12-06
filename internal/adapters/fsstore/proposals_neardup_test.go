package fsstore

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestProposalNearDuplicateMarkerRoundTrip: the marker is written as
// near_duplicate_of only when set and read back unchanged, so a proposal
// written before the field existed stays byte-compatible. The marker is
// outside the payload hash, so a rerun that only adds it still writes it.
func TestProposalNearDuplicateMarkerRoundTrip(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)

	plain := testProposal(project.ID)
	if _, err := store.Put(ctx, plain); err != nil {
		t.Fatalf("Put plain: %v", err)
	}
	raw, err := os.ReadFile(proposalTestPath(store, project.ID, plain.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "near_duplicate_of") {
		t.Fatalf("unset marker was written:\n%s", raw)
	}

	marked := testProposal(project.ID)
	marked.NearDuplicateOf = "note-20261104-retry-budget-01JTEST"
	marked = marked.WithPayloadHash()
	if marked.PayloadHash != plain.WithPayloadHash().PayloadHash {
		t.Fatal("marker changed the payload hash")
	}
	if _, err := store.Put(ctx, marked); err != nil {
		t.Fatalf("Put marked: %v", err)
	}
	raw, err = os.ReadFile(proposalTestPath(store, project.ID, marked.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `near_duplicate_of: "note-20261104-retry-budget-01JTEST"`) {
		t.Fatalf("marker missing from frontmatter:\n%s", raw)
	}
	got, err := store.Get(ctx, project.ID, marked.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.NearDuplicateOf != marked.NearDuplicateOf || got.PayloadHash != marked.PayloadHash {
		t.Fatalf("read back marker %q hash %q", got.NearDuplicateOf, got.PayloadHash)
	}
}
