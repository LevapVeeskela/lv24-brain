package recipes

import (
	"context"
	"fmt"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// takeaways-sft (spec S6 §4): input is the trigger of an accepted takeaway
// plus a project context line, output the recommendation, phrased "Do:" for
// a positive takeaway and "When: …" / "Do instead: …" for a negative one.

const (
	takeawaysSFTName    = "takeaways-sft"
	takeawaysSFTVersion = 1

	takeawaySystem      = "You are an engineering assistant. Given a situation in a project, recommend what to do, based on lessons from earlier work sessions."
	takeawayInstruction = "Recommend how to handle this situation."
	labelProject        = "Project:"
	labelArea           = "area:"
	labelWhen           = "When:"
	labelDoInstead      = "Do instead:"

	// Weight of a takeaway example (near-duplicates keep the higher one):
	//
	//	w = clamp(takeawayBaseWeight
	//	          + takeawaySeenStep    * min(max(seen-1, 0), takeawaySeenCap)
	//	          + takeawayHelpfulStep * clamp(up-down, -takeawayHelpfulCap, takeawayHelpfulCap),
	//	          takeawayMinWeight, takeawayMaxWeight)
	//
	// It is finite, bounded to [0.25, 5] and does not decrease when seen or
	// the net helpfulness grows.
	takeawayBaseWeight  = 1.0
	takeawaySeenStep    = 0.25
	takeawaySeenCap     = 8
	takeawayHelpfulStep = 0.25
	takeawayHelpfulCap  = 8
	takeawayMinWeight   = 0.25
	takeawayMaxWeight   = 5.0

	// takeawayDownVoted: a takeaway whose net helpfulness (up - down) is at
	// or below it is skipped; later sessions found it unhelpful.
	takeawayDownVoted = -2
)

// Skip reasons of takeaways-sft.
const (
	SkipNotAccepted      = "not_accepted"
	SkipNoTrigger        = "no_trigger"
	SkipNoRecommendation = "no_recommendation"
	SkipDownVoted        = "down_voted"
)

// Meta keys of takeaways-sft.
const (
	metaPolarity = "polarity"
	metaCategory = "category"
)

type takeawaysSFT struct{}

func init() { register(takeawaysSFT{}) }

func (takeawaysSFT) Name() string               { return takeawaysSFTName }
func (takeawaysSFT) Version() int               { return takeawaysSFTVersion }
func (takeawaysSFT) Shape() domain.DatasetShape { return domain.DatasetShapeInstruction }

func (takeawaysSFT) Info() dataset.RecipeInfo {
	return dataset.RecipeInfo{
		Summary: "One accepted takeaway: the user turn holds its trigger and a project line, the answer its recommendation.",
		Labels: []string{
			"input: \"Project: <name>; area: <category>\" and \"Situation: <trigger>\"",
			"output: \"Do: <recommendation>\" for a positive takeaway; \"When: <trigger>\" then \"Do instead: <recommendation>\" for a negative one (a negative's recommendation says what to do instead of what failed, spec S2 §4)",
			"meta.project, meta.polarity, meta.category: written by the chat format only",
		},
		Limits: []string{
			"Sources are accepted project takeaways; unreviewed (auto-accepted) ones only with --include-unreviewed; global takeaways never.",
			fmt.Sprintf("Skipped and counted: pair_only (rejected or retired), not_accepted (proposed), no_trigger, no_recommendation, down_voted (up - down <= %d).", takeawayDownVoted),
			"A takeaway records no separate failed approach (only its body names it), so the negative answer restates the situation and what to do instead.",
			fmt.Sprintf("Weight: clamp(%.2f + %.2f*min(max(seen-1,0),%d) + %.2f*clamp(up-down,-%d,%d), %.2f, %.2f); it only ranks near-duplicates.",
				takeawayBaseWeight, takeawaySeenStep, takeawaySeenCap, takeawayHelpfulStep, takeawayHelpfulCap, takeawayHelpfulCap,
				takeawayMinWeight, takeawayMaxWeight),
			sharedSplitLimit,
			fmt.Sprintf("Version %d.", takeawaysSFTVersion),
		},
		Needs: []string{"S2"},
	}
}

func (takeawaysSFT) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	names := projectNames(snap)
	for _, t := range snap.Takeaways {
		if err := ctx.Err(); err != nil {
			return err
		}
		if reason := takeawaySkipReason(snap, t); reason != "" {
			snap.Skip(reason)
			continue
		}
		err := emit(domain.DatasetExample{
			Sources:     []domain.DatasetSourceRef{dataset.RefTakeaway(t)},
			GroupKeys:   nonEmpty([]string{sessionGroupKey(t.ProjectID, t.Session)}),
			Weight:      takeawayWeight(t),
			System:      takeawaySystem,
			Instruction: takeawayInstruction,
			Input:       takeawayInput(names[t.ProjectID], t),
			Output:      takeawayAnswer(t),
			Meta: map[string]string{metaProject: t.ProjectID, metaPolarity: string(t.Polarity),
				metaCategory: string(t.Category)},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func takeawaySkipReason(snap *dataset.Snapshot, t domain.Takeaway) string {
	switch {
	case snap.PairOnly(dataset.RefTakeaway(t)):
		return SkipPairOnly
	case t.Status != domain.TakeawayAccepted:
		return SkipNotAccepted
	case strings.TrimSpace(t.Trigger) == "":
		return SkipNoTrigger
	case strings.TrimSpace(t.Recommendation) == "":
		return SkipNoRecommendation
	case t.Helpful.Up-t.Helpful.Down <= takeawayDownVoted:
		return SkipDownVoted
	default:
		return ""
	}
}

// takeawayInput renders the project line and the situation.
func takeawayInput(projectName string, t domain.Takeaway) string {
	line := labelProject + " " + projectName
	if t.Category.Valid() {
		line += "; " + labelArea + " " + string(t.Category)
	}
	return line + "\n" + labelSituation + " " + strings.TrimSpace(t.Trigger)
}

// takeawayAnswer renders the recommendation by polarity.
func takeawayAnswer(t domain.Takeaway) string {
	if t.Polarity == domain.TakeawayNegative {
		return labelWhen + " " + strings.TrimSpace(t.Trigger) + "\n" + labelDoInstead + " " + strings.TrimSpace(t.Recommendation)
	}
	return doAnswer(t.Recommendation)
}

// takeawayWeight is the formula stated at takeawayBaseWeight.
func takeawayWeight(t domain.Takeaway) float64 {
	seen := min(max(t.Seen-1, 0), takeawaySeenCap)
	net := min(max(t.Helpful.Up-t.Helpful.Down, -takeawayHelpfulCap), takeawayHelpfulCap)
	w := takeawayBaseWeight + takeawaySeenStep*float64(seen) + takeawayHelpfulStep*float64(net)
	return min(max(w, takeawayMinWeight), takeawayMaxWeight)
}

// projectNames maps the project ids of the snapshot to their names (the id
// when a project has no name).
func projectNames(snap *dataset.Snapshot) map[string]string {
	out := make(map[string]string, len(snap.Projects))
	for _, p := range snap.Projects {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = p.ID
		}
		out[p.ID] = name
	}
	return out
}

// sessionGroupKey is the recipe group key of a session, named by its project
// and harness session id (the id records and takeaways carry). The build
// prefixes recipe keys with "recipe:", which sorts before every key the
// snapshot adds, so when a split component holds one session its root, and
// therefore its split, is the same in every recipe built with the same seed.
// A component that joins several sessions (a reinforced takeaway, a shared
// trigger or topic key) is joined differently per recipe, so no cross-recipe
// guarantee holds for it.
func sessionGroupKey(project, native string) string {
	native = strings.TrimSpace(native)
	if native == "" {
		return ""
	}
	return "session:" + project + "\x00" + native
}
