package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestIdeaBacklogKeysValidate(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	valid := testIdea()
	valid.Status = IdeaDoing
	valid.Claim = &IdeaClaim{Session: "s-1", Harness: "claude", Machine: "laptop", At: at, From: IdeaSomeday}
	valid.Completion = &IdeaCompletion{Session: "s-1", Harness: "claude", Commit: "0123abc", By: IdeaCompletedByAgent}
	valid.Deferred = &IdeaDeferred{Session: "s-1", Harness: "claude", Why: "found while fixing sync", Seen: 1, LastSeenAt: at}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid backlog keys: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Idea)
		field  string
	}{
		{"claim without at", func(i *Idea) { i.Claim.At = time.Time{} }, "idea.claim.at"},
		{"claim from doing", func(i *Idea) { i.Claim.From = IdeaDoing }, "idea.claim.from"},
		{"claim machine control", func(i *Idea) { i.Claim.Machine = "a\nb" }, "idea.claim.machine"},
		{"claim session spaces", func(i *Idea) { i.Claim.Session = " s" }, "idea.claim.session"},
		{"completion by", func(i *Idea) { i.Completion.By = "robot" }, "idea.completion.by"},
		{"completion short commit", func(i *Idea) { i.Completion.Commit = "abc12" }, "idea.completion.commit"},
		{"completion non-hex commit", func(i *Idea) { i.Completion.Commit = "xyz12345" }, "idea.completion.commit"},
		{"completion long commit", func(i *Idea) { i.Completion.Commit = strings.Repeat("a", 65) }, "idea.completion.commit"},
		{"deferred why empty", func(i *Idea) { i.Deferred.Why = " " }, "idea.deferred.why"},
		{"deferred why two lines", func(i *Idea) { i.Deferred.Why = "one\ntwo" }, "idea.deferred.why"},
		{"deferred why too long", func(i *Idea) { i.Deferred.Why = strings.Repeat("я", MaxIdeaDeferredWhyChars+1) }, "idea.deferred.why"},
		{"deferred seen zero", func(i *Idea) { i.Deferred.Seen = 0 }, "idea.deferred.seen"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idea := valid
			claim, completion, deferred := *valid.Claim, *valid.Completion, *valid.Deferred
			idea.Claim, idea.Completion, idea.Deferred = &claim, &completion, &deferred
			tc.mutate(&idea)
			err := idea.Validate()
			var validation *ValidationError
			if !errors.As(err, &validation) || validation.Field != tc.field {
				t.Fatalf("Validate() = %v, want field %s", err, tc.field)
			}
		})
	}
}

func TestIdeaCommitLengths(t *testing.T) {
	for _, commit := range []string{"abcdef0", strings.Repeat("F", 40), strings.Repeat("0", 64)} {
		if err := ValidateIdeaCommit(commit); err != nil {
			t.Fatalf("ValidateIdeaCommit(%q) = %v", commit, err)
		}
	}
}

func TestIdeaClaimLiveStaleAndHolder(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	idea := testIdea()
	idea.Claim = &IdeaClaim{Session: "s-1", Harness: "codex", At: at}
	if idea.LiveClaim() != nil {
		t.Fatal("a claim on an open idea is not live")
	}
	idea.Status = IdeaDoing
	if idea.LiveClaim() == nil {
		t.Fatal("a claim on a doing idea is live")
	}
	if idea.Claim.Stale(at.Add(IdeaClaimStaleAfter - time.Minute)) {
		t.Fatal("a claim younger than the limit is not stale")
	}
	if !idea.Claim.Stale(at.Add(IdeaClaimStaleAfter)) {
		t.Fatal("a claim at the limit is stale")
	}
	if !idea.Claim.SameHolder("s-1") || idea.Claim.SameHolder("s-2") || idea.Claim.SameHolder("") {
		t.Fatal("SameHolder compares the session")
	}
	if got := idea.Claim.Holder(); got != "codex" {
		t.Fatalf("Holder() = %q", got)
	}
	if got := (IdeaClaim{At: at}).Holder(); got != "owner" {
		t.Fatalf("owner Holder() = %q", got)
	}
}

func TestIdeaAwaitingConfirmationAndAcceptance(t *testing.T) {
	idea := testIdea()
	idea.Status = IdeaDone
	idea.Completion = &IdeaCompletion{By: IdeaCompletedByAgent}
	if !idea.AwaitingConfirmation() {
		t.Fatal("an unconfirmed agent completion awaits confirmation")
	}
	idea.Completion.Confirmed = true
	if idea.AwaitingConfirmation() {
		t.Fatal("a confirmed completion does not")
	}
	deferred := testIdea()
	deferred.Status = IdeaSomeday
	deferred.Deferred = &IdeaDeferred{Session: "s", Why: "later", Seen: 1}
	deferred.Provenance = Provenance{Origin: OriginAgent}
	if !deferred.AwaitingAcceptance() {
		t.Fatal("an unreviewed deferred idea awaits acceptance")
	}
	deferred.Reviewed = true
	if deferred.AwaitingAcceptance() {
		t.Fatal("an accepted deferred idea does not")
	}
}
