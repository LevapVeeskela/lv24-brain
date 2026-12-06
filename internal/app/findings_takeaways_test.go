package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func isTakeawayFinding(kind FindingKind) bool {
	return kind == FindingTakeawayProposed || kind == FindingTakeawayUnhelpful ||
		kind == FindingTakeawayContradiction || kind == FindingTakeawayUnreadable
}

// failingTakeawayStore lists with an error, or with problem files.
type failingTakeawayStore struct {
	ports.TakeawayStore
	err      error
	problems []ports.RecordProblem
}

func (s failingTakeawayStore) ListTakeaways(ctx context.Context, filter ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	if s.err != nil {
		return nil, nil, s.err
	}
	takeaways, _, err := s.TakeawayStore.ListTakeaways(ctx, filter)
	return takeaways, s.problems, err
}

func TestTakeawayFindingsComeLastSeenFirstAndSuggestRetirement(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Connector note", Body: "unreviewed external text",
		Provenance: domain.Provenance{Origin: domain.OriginConnector}}); err != nil {
		t.Fatal(err)
	}
	reinforced := agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database")
	reinforced.ReinforcedBy = []string{"native-2", "native-3"}
	reinforced = f.createTakeaway(t, reinforced)
	*f.clock = f.clock.Add(time.Minute)
	newer := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayPositive, "Cache the module downloads in CI"))
	global := f.createTakeaway(t, agentTakeaway(t, "", domain.TakeawayNegative, "Never push with force to shared branches"))
	misleading := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Pin the toolchain before upgrading"))
	f.lessonsAccept(t, misleading.ID, domain.TakeawayReviewerHuman, func(t *domain.Takeaway) { t.Helpful.Down = 3 })
	mixed := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Rebuild the index after a schema bump"))
	f.lessonsAccept(t, mixed.ID, domain.TakeawayReviewerHuman, func(t *domain.Takeaway) { t.Helpful = domain.TakeawayHelpful{Up: 1, Down: 5} })

	// Act
	findings, err := f.app.Findings(ctx, "demo")

	// Assert
	if err != nil {
		t.Fatalf("Findings: %v", err)
	}
	first := -1
	for i, finding := range findings {
		if isTakeawayFinding(finding.Kind) && first < 0 {
			first = i
		}
		if !isTakeawayFinding(finding.Kind) && first >= 0 {
			t.Fatalf("finding %s at %d follows a takeaway finding", finding.Kind, i)
		}
	}
	if first <= 0 || findings[0].Kind != FindingQuarantined {
		t.Fatalf("findings = %+v, want the existing findings first", findings)
	}
	takeaways := findings[first:]
	var proposedIDs []string
	var unhelpful []Finding
	for _, finding := range takeaways {
		switch finding.Kind {
		case FindingTakeawayProposed:
			proposedIDs = append(proposedIDs, finding.Evidence)
		case FindingTakeawayUnhelpful:
			unhelpful = append(unhelpful, finding)
		}
		if strings.Contains(finding.Message, "Running the kiwi") || strings.Contains(finding.Message, "Run them serially") {
			t.Fatalf("finding carries takeaway text: %q", finding.Message)
		}
		if finding.Why == "" || finding.Next == "" || !finding.Severity.Valid() {
			t.Fatalf("finding %s explains nothing: %+v", finding.Kind, finding)
		}
	}
	if len(proposedIDs) != 3 || proposedIDs[0] != reinforced.ID {
		t.Fatalf("proposed = %v, want 3 with the reinforced %s first", proposedIDs, reinforced.ID)
	}
	if !strings.Contains(strings.Join(proposedIDs, " "), global.ID) || !strings.Contains(strings.Join(proposedIDs, " "), newer.ID) {
		t.Fatalf("proposed = %v, want the global and the newer one too", proposedIDs)
	}
	if len(unhelpful) != 1 || unhelpful[0].Evidence != misleading.ID || !strings.Contains(unhelpful[0].Fix, "retire "+misleading.ID) {
		t.Fatalf("unhelpful = %+v, want a retire suggestion for %s only", unhelpful, misleading.ID)
	}
	if takeaways[len(takeaways)-1].Kind != FindingTakeawayUnhelpful {
		t.Fatalf("last finding = %s, want the unhelpful one after the proposed list", takeaways[len(takeaways)-1].Kind)
	}
}

func TestProposedTakeawayFindingsAreCapped(t *testing.T) {
	// Arrange
	takeaways := make([]domain.Takeaway, 0, takeawayReviewLimit+2)
	for i := range takeawayReviewLimit + 2 {
		takeaway := agentTakeaway(t, "demo", domain.TakeawayNegative, fmt.Sprintf("Recommendation number %d for the kiwi tests", i))
		takeaways = append(takeaways, takeaway)
	}

	// Act
	findings := proposedTakeawayFindings(takeaways)

	// Assert
	if len(findings) != takeawayReviewLimit+1 || !strings.HasPrefix(findings[takeawayReviewLimit].Message, "2 more proposed takeaways") {
		t.Fatalf("got %d findings, last %q", len(findings), findings[len(findings)-1].Message)
	}
	if findings[takeawayReviewLimit].Evidence != TakeawayProposedOverflowEvidence {
		t.Fatalf("overflow evidence = %q, want the stable key", findings[takeawayReviewLimit].Evidence)
	}
	if want := "a person reviews it with `brain takeaway accept|reject " + takeaways[0].ID + "`"; findings[0].Fix != want {
		t.Fatalf("hint = %q, want %q", findings[0].Fix, want)
	}
}

func TestUnhelpfulProposedTakeawaySuggestsRejection(t *testing.T) {
	takeaway := agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database")
	takeaway.Helpful.Down = 4
	closed := takeaway
	closed.Status = domain.TakeawayRejected

	findings := unhelpfulTakeawayFindings([]domain.Takeaway{takeaway, closed})

	if len(findings) != 1 || findings[0].Fix != "brain takeaway reject "+takeaway.ID {
		t.Fatalf("findings = %+v, want one reject suggestion", findings)
	}
}

func TestTakeawayContradictionFindingsConvertPairs(t *testing.T) {
	// Arrange
	first := agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database")
	second := agentTakeaway(t, "demo", domain.TakeawayPositive, "Run them in parallel with one database each")
	pairs := [][2]domain.Takeaway{{first, second}, {first, {}}}

	// Act
	findings := finalizeFindings(takeawayContradictionFindings(pairs))

	// Assert
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want one (the pair with an empty id is skipped)", findings)
	}
	finding := findings[0]
	if finding.Kind != FindingTakeawayContradiction || finding.Severity != SeverityWarn ||
		finding.Evidence != first.ID+", "+second.ID || !strings.Contains(finding.Message, "negative") ||
		!strings.Contains(finding.Message, "positive") || strings.Contains(finding.Message, "Run them serially") {
		t.Fatalf("finding = %+v", finding)
	}
	if empty := takeawayContradictionFindings(nil); len(empty) != 0 {
		t.Fatalf("no pairs = %+v", empty)
	}
}

func TestTakeawayFindingsAreAbsentWithoutATakeawayStore(t *testing.T) {
	// Arrange: the session fixture has no takeaway store, as in server mode.
	f := newSessionIndexFixture(t, nil)

	// Act
	direct := f.app.takeawayFindings(context.Background(), "demo")
	findings, err := f.app.Findings(context.Background(), "demo")

	// Assert
	if direct != nil || err != nil {
		t.Fatalf("takeawayFindings = %v; Findings err %v", direct, err)
	}
	for _, finding := range findings {
		if isTakeawayFinding(finding.Kind) {
			t.Fatalf("takeaway finding without a store: %+v", finding)
		}
	}
}

func TestTakeawayFindingsDegradeOnAStoreError(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
	f.app.deps.Takeaways = failingTakeawayStore{TakeawayStore: f.takeaways,
		err: errors.New("broken takeaway Running the kiwi integration packages")}
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Connector note", Body: "unreviewed external text",
		Provenance: domain.Provenance{Origin: domain.OriginConnector}}); err != nil {
		t.Fatal(err)
	}

	// Act
	findings, err := f.app.Findings(ctx, "demo")
	_, fixErr := f.app.FixFindings(ctx, "demo", nil)
	digest, digestErr := f.app.Digest(ctx, DigestOptions{ProjectID: "demo"})

	// Assert
	if err != nil || fixErr != nil || digestErr != nil || len(digest.Projects) != 1 {
		t.Fatalf("Findings %v, FixFindings %v, Digest %v (%d projects)", err, fixErr, digestErr, len(digest.Projects))
	}
	var takeaway []Finding
	for _, finding := range findings {
		if isTakeawayFinding(finding.Kind) {
			takeaway = append(takeaway, finding)
		}
	}
	if len(takeaway) != 1 || takeaway[0].Kind != FindingTakeawayUnreadable || takeaway[0].Severity != SeverityWarn ||
		takeaway[0].Evidence != TakeawayStoreEvidence {
		t.Fatalf("takeaway findings = %+v, want one takeaway-unreadable warning", takeaway)
	}
	if strings.Contains(takeaway[0].Message, "kiwi") || findings[0].Kind != FindingQuarantined {
		t.Fatalf("findings = %+v, want the other findings kept and no takeaway text", findings)
	}
}

func TestTakeawayFindingsReportSkippedFiles(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
	root := f.app.cfg.DataDir
	problems := make([]ports.RecordProblem, 0, maxListedProblems+1)
	for i := range maxListedProblems + 1 {
		problems = append(problems, ports.RecordProblem{
			Path: filepath.Join(root, "projects", "demo", "takeaways", fmt.Sprintf("broken-%d.md", i)), Kind: "takeaway",
			Reason: "parse error near Running the kiwi integration packages",
		})
	}
	f.app.deps.Takeaways = failingTakeawayStore{TakeawayStore: f.takeaways, problems: problems}

	// Act
	findings := f.app.takeawayFindings(context.Background(), "demo")

	// Assert
	if len(findings) != 2 || findings[0].Kind != FindingTakeawayProposed {
		t.Fatalf("findings = %+v, want the proposed one and one problem finding", findings)
	}
	problem := findings[1]
	if problem.Kind != FindingTakeawayUnreadable || !strings.HasPrefix(problem.Message, fmt.Sprintf("%d takeaway files", len(problems))) ||
		!strings.Contains(problem.Message, "projects/demo/takeaways/broken-0.md") || strings.Contains(problem.Message, "kiwi") {
		t.Fatalf("problem finding = %+v", problem)
	}
}
