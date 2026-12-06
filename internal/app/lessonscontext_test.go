package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const lessonsContextQuery = "kiwi integration packages"

func (f *packFixture) reindex(t *testing.T) {
	t.Helper()
	if _, err := f.app.Reindex(context.Background(), IndexOptions{}); err != nil {
		t.Fatalf("Reindex: %v", err)
	}
}

func (f *packFixture) lessonsContext(t *testing.T, budget int) ContextResult {
	t.Helper()
	result, err := f.app.Context(context.Background(), ContextOptions{ProjectID: "demo", Query: lessonsContextQuery, TokenBudget: budget})
	if err != nil {
		t.Fatalf("Context: %v", err)
	}
	return result
}

func lessonIDsOf(lessons []Lesson) []string {
	ids := make([]string, 0, len(lessons))
	for _, lesson := range lessons {
		ids = append(ids, lesson.ID)
	}
	return ids
}

func sectionNames(pack ContextPack) []string {
	names := make([]string, 0, len(pack.Sections))
	for _, section := range pack.Sections {
		names = append(names, section.Name)
	}
	return names
}

func TestContextLessonsCap(t *testing.T) {
	cases := map[int]int{999: 0, 1000: 100, 2500: 250, 4000: 400, 20000: 400}
	for budget, want := range cases {
		if got := contextLessonsCap(budget); got != want {
			t.Errorf("contextLessonsCap(%d) = %d, want %d", budget, got, want)
		}
	}
}

// TestContextLessonsLayerEligibility: the layer holds accepted takeaways of
// the project and global ones that match the task; a proposed one, another
// project's and a stale index row (retired after indexing) inject nothing.
func TestContextLessonsLayerEligibility(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	project := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
	global := f.createTakeaway(t, agentTakeaway(t, "", domain.TakeawayNegative, "Never share one database between packages"))
	f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Stays proposed and is never shown"))
	other := f.createTakeaway(t, agentTakeaway(t, "other", domain.TakeawayNegative, "Belongs to another project only"))
	stale := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayPositive, "Retired after the index was built"))
	for _, id := range []string{project.ID, other.ID, stale.ID} {
		f.lessonsAccept(t, id, domain.TakeawayReviewerHuman, nil)
	}
	f.lessonsAccept(t, global.ID, domain.TakeawayReviewerHuman, func(t *domain.Takeaway) { t.Seen = 3 })
	f.reindex(t)
	if _, err := f.takeaways.MutateTakeaway(ctx, "demo", stale.ID, time.Time{}, func(t *domain.Takeaway) error {
		next, err := domain.ApplyTakeawayTransition(*t, domain.TakeawayRetired, domain.TakeawayReviewerHuman, f.clock.Add(time.Minute))
		*t = next
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Act
	result := f.lessonsContext(t, 0)

	// Assert
	if got, want := lessonIDsOf(result.Lessons), []string{global.ID, project.ID}; !slices.Equal(got, want) {
		t.Fatalf("lessons = %v, want %v", got, want)
	}
	if names := sectionNames(result.Pack); len(names) < 2 || names[0] != ContextLayerCore || names[1] != ContextLayerLessons {
		t.Fatalf("sections = %v, want core then lessons", names)
	}
	if !strings.Contains(result.Summary, LessonsHeading) || strings.Contains(result.Summary, "Retired after the index") {
		t.Fatalf("summary lessons wrong:\n%s", result.Summary)
	}
	if result.Pack.TotalTokens > result.Pack.Budget {
		t.Fatalf("total %d over budget %d", result.Pack.TotalTokens, result.Pack.Budget)
	}
	line, ok := ContextLessonsExplainLine(result.Pack)
	if !ok || !strings.HasSuffix(line, "2 lessons") {
		t.Fatalf("explain line = %q, %v", line, ok)
	}
}

// TestContextLessonsLayerStaysWithinItsCap fills the store with more matching
// lessons than fit and checks the layer never passes its cap or the count.
func TestContextLessonsLayerStaysWithinItsCap(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	for i := range 9 {
		recommendation := fmt.Sprintf("Lesson %d: run the kiwi packages serially, pin the database image and reset the schema before each run", i)
		created := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, recommendation))
		f.lessonsAccept(t, created.ID, domain.TakeawayReviewerHuman, nil)
	}
	f.reindex(t)

	for _, budget := range []int{1000, 2500, 8000} {
		// Act
		result := f.lessonsContext(t, budget)

		// Assert
		section, ok := contextSection(result.Pack, ContextLayerLessons)
		if !ok {
			t.Fatalf("budget %d: no lessons layer", budget)
		}
		capTokens := contextLessonsCap(budget)
		if section.Cap != capTokens || section.Tokens > capTokens || len(result.Lessons) > contextLessonsMax {
			t.Errorf("budget %d: %d tokens of cap %d (section cap %d), %d lessons", budget, section.Tokens, capTokens, section.Cap, len(result.Lessons))
		}
		if result.Pack.TotalTokens > budget {
			t.Errorf("budget %d: total %d tokens", budget, result.Pack.TotalTokens)
		}
	}
}

// TestContextLessonsLayerAbsent: no layer below the minimum budget, with
// reflection.mode off, without a takeaway store (server mode) or without a
// match; none of these is an error.
func TestContextLessonsLayerAbsent(t *testing.T) {
	cases := map[string]func(f *packFixture) int{
		"small budget": func(*packFixture) int { return contextLessonsMinBudget - 1 },
		"mode off": func(f *packFixture) int {
			f.app.cfg.Reflection.Mode = config.ReflectionModeOff
			return 0
		},
		"no takeaway store": func(f *packFixture) int {
			f.app.deps.Takeaways = nil
			return 0
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f := newPackFixture(t)
			created := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
			f.lessonsAccept(t, created.ID, domain.TakeawayReviewerHuman, nil)
			f.reindex(t)
			budget := setup(f)

			// Act
			result := f.lessonsContext(t, budget)

			// Assert
			if len(result.Lessons) != 0 || strings.Contains(result.Summary, LessonsHeading) {
				t.Fatalf("lessons %v in\n%s", lessonIDsOf(result.Lessons), result.Summary)
			}
			if _, ok := contextSection(result.Pack, ContextLayerLessons); ok {
				t.Fatal("pack has a lessons section")
			}
			for _, skipped := range result.Skipped {
				if strings.Contains(skipped, "lessons") {
					t.Fatalf("skipped %q", skipped)
				}
			}
		})
	}
}

// TestContextLessonsStrictHitsComeFirst: a lesson that matches every term of
// the task precedes a heavily seen lesson that matches only part of it, and a
// lesson sharing one word of a three-term task is not injected at all.
func TestContextLessonsStrictHitsComeFirst(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	withTrigger := func(trigger, recommendation string) string {
		draft := agentTakeaway(t, "demo", domain.TakeawayNegative, recommendation)
		draft.Trigger = trigger
		created := f.createTakeaway(t, draft)
		f.lessonsAccept(t, created.ID, domain.TakeawayReviewerHuman, func(t *domain.Takeaway) {
			if trigger != "Running the kiwi integration packages" {
				t.Seen = 50
			}
		})
		return created.ID
	}
	strict := withTrigger("Running the kiwi integration packages", "Run them serially with one database")
	partial := withTrigger("Building the kiwi packages image", "Pin the base image digest")
	oneWord := withTrigger("Unpacking a release tarball", "Check the packages list first")
	f.reindex(t)

	// Act
	result := f.lessonsContext(t, 0)

	// Assert
	if got, want := lessonIDsOf(result.Lessons), []string{strict, partial}; !slices.Equal(got, want) {
		t.Fatalf("lessons = %v, want %v (one-word match %s must be absent)", got, want, oneWord)
	}
}
