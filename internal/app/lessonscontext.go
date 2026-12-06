package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/searchnorm"
	"github.com/levapveeskela/lv24-brain/internal/textbudget"
)

// ContextLayerLessons is the `brain context` layer of accepted takeaways whose
// trigger or recommendation match the task (spec S2 §8). Like the ideas layer
// it is prose with a fixed cap; the Markdown places it right after the core.
const ContextLayerLessons = "lessons"

const (
	// contextLessonsCapTokens is the largest lessons layer, about five lesson
	// lines of typical length. Like the ideas pointer it is a fixed cap, not a
	// proportional share: lessons must never starve the task's own records.
	contextLessonsCapTokens = 400
	// contextLessonsShare caps the layer at this share of a small budget, so a
	// 1000-token answer spends at most 100 tokens on lessons.
	contextLessonsShare = 0.10
	// contextLessonsMinBudget is the smallest total budget that includes the
	// layer, the same floor as the ideas pointer.
	contextLessonsMinBudget = contextIdeasMinBudget
	// contextLessonsMax bounds the lessons of one answer before the token cap.
	contextLessonsMax = 5
	// contextLessonsSearchLimit is how many hits one pass reads back.
	contextLessonsSearchLimit = 20
)

// contextLessonsCap is the token cap of the layer for a total budget; zero
// means the budget is too small for the layer.
func contextLessonsCap(budget int) int {
	if budget < contextLessonsMinBudget {
		return 0
	}
	return min(contextLessonsCapTokens, int(math.Round(contextLessonsShare*float64(budget))))
}

// contextLessons selects the lessons of one task and renders them within the
// cap. It fails open: server mode, a missing index and reflection.mode off give
// no layer and no error; a search failure gives no layer and an error the
// caller reports as skipped.
func (a *App) contextLessons(ctx context.Context, projectID, query, harness string, budget int) ([]Lesson, string, error) {
	capTokens := contextLessonsCap(budget)
	if capTokens == 0 || a.deps.Index == nil || a.cfg.Reflection.EffectiveMode() == config.ReflectionModeOff {
		return nil, "", nil
	}
	store, err := a.takeawayStore()
	if errors.Is(err, domain.ErrUnsupported) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	strict, relaxed, err := a.lessonHits(ctx, projectID, query)
	if err != nil {
		return nil, "", err
	}
	pick := lessonPicker{ctx: ctx, store: store, projectID: projectID, quarantine: a.cfg.Security.QuarantineAgent}
	pick.harness, _ = SessionHarnessSlug(harness)
	// Every strict (all-terms) lesson ranks above every relaxed one; the
	// lessons order applies within each group.
	ranked := dedupLessons(append(pick.group(strict, nil, 0), pick.group(relaxed, lessonTerms(query), relaxedMinTerms(query))...))
	lessons := make([]Lesson, 0, min(len(ranked), contextLessonsMax))
	for _, takeaway := range ranked[:min(len(ranked), contextLessonsMax)] {
		lessons = append(lessons, lessonOf(takeaway))
	}
	lessons, text := fitLessons(lessons, capTokens)
	return lessons, text, nil
}

// lessonPicker turns index hits into eligible takeaways of one task.
type lessonPicker struct {
	ctx        context.Context
	store      ports.TakeawayStore
	projectID  string
	harness    string
	quarantine bool
}

// group reads hits back, keeps the eligible takeaways that match at least
// minTerms of terms (minTerms 0: no term check) and sorts them in lessons
// order.
func (p lessonPicker) group(hits []ports.Hit, terms []string, minTerms int) []domain.Takeaway {
	out := make([]domain.Takeaway, 0, len(hits))
	for _, hit := range hits {
		takeaway, ok := readLessonHit(p.ctx, p.store, p.projectID, hit)
		if ok && lessonEligible(takeaway, p.harness, p.quarantine) &&
			(minTerms == 0 || lessonTermMatches(takeaway, terms) >= minTerms) {
			out = append(out, takeaway)
		}
	}
	out = dedupLessons(out)
	slices.SortFunc(out, compareLessons)
	return out
}

// relaxedMinTerms is how many task terms a relaxed (any-term) hit must match:
// two when the task has three or more terms, so one shared word is not enough;
// otherwise one.
func relaxedMinTerms(query string) int {
	if searchTermCount(query) >= 3 {
		return 2
	}
	return 1
}

// lessonHits runs the lessons query: accepted takeaways of the project and the
// global ones. The strict pass (every term) goes first; when it finds fewer
// than the limit and the task has more than one term, a pass that accepts any
// term adds the rest. relaxed holds only hits the strict pass did not return.
func (a *App) lessonHits(ctx context.Context, projectID, query string) (strict, relaxed []ports.Hit, err error) {
	base := ports.Query{
		Text: query, ProjectID: projectID, AlsoProjectIDs: []string{takeawayGlobalIndexProject},
		Kinds: []string{ports.RecordTakeaway}, Status: string(domain.TakeawayAccepted),
		Order: ports.SearchOrderLessons, Limit: contextLessonsSearchLimit, Now: a.now(),
		MatchMode: ports.MatchModeAll,
	}
	strict, err = a.deps.Index.Search(ctx, base)
	if err != nil {
		return nil, nil, fmt.Errorf("lessons: %w", err)
	}
	if len(strict) >= contextLessonsSearchLimit || searchTermCount(query) < 2 {
		return strict, nil, nil
	}
	anyTerm := base
	anyTerm.MatchMode = ports.MatchModeAny
	more, err := a.deps.Index.Search(ctx, anyTerm)
	if err != nil {
		return nil, nil, fmt.Errorf("lessons: %w", err)
	}
	inStrict := hitKeys(strict)
	for _, hit := range more {
		if !inStrict[hitKey(hit)] {
			relaxed = append(relaxed, hit)
		}
	}
	return strict, relaxed, nil
}

// lessonTerms splits a task into lowercase search terms the way the index
// does: whitespace-separated, trimmed to letters and digits, a term of
// searchnorm.MinTermRunes or more reduced to its word-form stem.
func lessonTerms(query string) []string {
	var terms []string
	for _, field := range strings.Fields(query) {
		term := strings.ToLower(strings.TrimFunc(field, isNotLetterOrDigit))
		if term == "" {
			continue
		}
		if stem, ok := searchnorm.Stem(term); ok {
			term = stem
		}
		terms = append(terms, term)
	}
	return terms
}

// lessonTermMatches counts the terms that occur in the trigger, the
// recommendation or the body: as a word prefix for a term of
// searchnorm.MinTermRunes or more, as a whole word otherwise.
func lessonTermMatches(takeaway domain.Takeaway, terms []string) int {
	words := strings.FieldsFunc(strings.ToLower(strings.ReplaceAll(
		takeaway.Trigger+" "+takeaway.Recommendation+" "+takeaway.Body, "ё", "е")), isNotLetterOrDigit)
	count := 0
	for _, term := range terms {
		prefix := utf8.RuneCountInString(term) >= searchnorm.MinTermRunes
		if slices.ContainsFunc(words, func(word string) bool {
			return word == term || (prefix && strings.HasPrefix(word, term))
		}) {
			count++
		}
	}
	return count
}

func isNotLetterOrDigit(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// readLessonHit reads a hit back through the takeaway store, so a stale index
// row (a takeaway since retired, rejected, edited or removed) never injects
// text. A hit of the synthetic global project maps back to the empty project
// id; a hit of any other project than the caller's is ignored.
func readLessonHit(ctx context.Context, store ports.TakeawayStore, projectID string, hit ports.Hit) (domain.Takeaway, bool) {
	owner := hit.ProjectID
	switch owner {
	case takeawayGlobalIndexProject:
		owner = ""
	case projectID:
	default:
		return domain.Takeaway{}, false
	}
	takeaway, err := store.GetTakeaway(ctx, owner, hit.ID)
	if err != nil || takeaway.ProjectID != owner {
		return domain.Takeaway{}, false
	}
	return takeaway, true
}

// lessonOf is the lesson of a takeaway with the text FormatLessons shows: one
// line each, hidden and line-breaking runes replaced, trigger and
// recommendation capped. Structured surfaces (MCP lessons[]) get no raw text.
func lessonOf(takeaway domain.Takeaway) Lesson {
	return Lesson{
		ID: lessonText(takeaway.ID), Polarity: takeaway.Polarity,
		Trigger:        truncateRunes(lessonText(takeaway.Trigger), lessonMaxTriggerRunes),
		Recommendation: truncateRunes(lessonText(takeaway.Recommendation), lessonMaxRecommendationRunes),
		Scope:          takeaway.Scope, Seen: takeaway.Seen,
	}
}

// fitLessons drops lessons from the end until FormatLessons fits capTokens. A
// lesson is never cut in half; nothing that fits renders as "".
func fitLessons(lessons []Lesson, capTokens int) ([]Lesson, string) {
	for count := len(lessons); count > 0; count-- {
		text := FormatLessons(lessons[:count])
		if textbudget.Tokens(text) <= capTokens {
			return lessons[:count], text
		}
	}
	return []Lesson{}, ""
}

// withLessonsSection puts the lessons layer into a pack that was filled with
// the remaining budget: the section goes right after the core, the pack budget
// becomes the full budget again and the total counts the lessons tokens.
func withLessonsSection(pack ContextPack, budget, capTokens int, text string) ContextPack {
	pack.Budget = budget
	if text == "" {
		return pack
	}
	tokens := textbudget.Tokens(text)
	section := ContextSection{Name: ContextLayerLessons, Cap: capTokens, Tokens: tokens, Text: text}
	at := 0
	if len(pack.Sections) > 0 && pack.Sections[0].Name == ContextLayerCore {
		at = 1
	}
	pack.Sections = slices.Insert(pack.Sections, at, section)
	pack.TotalTokens += tokens
	return pack
}

// ContextLessonsExplainLine is the budget line of the lessons layer for
// `brain context --explain`, false when the answer has no lessons layer.
func ContextLessonsExplainLine(pack ContextPack) (string, bool) {
	section, ok := contextSection(pack, ContextLayerLessons)
	if !ok {
		return "", false
	}
	lines := strings.Count(section.Text, "\n- ")
	return fmt.Sprintf("%s: %d/%d tokens, %d lessons", ContextLayerLessons, section.Tokens, section.Cap, lines), true
}
