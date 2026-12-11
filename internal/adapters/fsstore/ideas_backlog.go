package fsstore

import (
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ideaClaimFrontmatter is the on-disk claim of a doing idea. The instant is a
// string, like every other idea time, so YAML never coerces it.
type ideaClaimFrontmatter struct {
	Session string            `yaml:"session,omitempty"`
	Harness string            `yaml:"harness,omitempty"`
	Machine string            `yaml:"machine,omitempty"`
	At      string            `yaml:"at,omitempty"`
	From    domain.IdeaStatus `yaml:"from,omitempty"`
}

// ideaCompletionFrontmatter is the on-disk completion of a done idea.
// confirmed is always written so an unconfirmed agent completion is explicit.
type ideaCompletionFrontmatter struct {
	Session   string                  `yaml:"session,omitempty"`
	Harness   string                  `yaml:"harness,omitempty"`
	Commit    string                  `yaml:"commit,omitempty"`
	By        domain.IdeaCompletionBy `yaml:"by"`
	Confirmed bool                    `yaml:"confirmed"`
}

// ideaDeferredFrontmatter is the on-disk marker of an idea an agent deferred.
type ideaDeferredFrontmatter struct {
	Session    string `yaml:"session,omitempty"`
	Harness    string `yaml:"harness,omitempty"`
	Why        string `yaml:"why"`
	Seen       int    `yaml:"seen"`
	LastSeenAt string `yaml:"last_seen_at,omitempty"`
}

func ideaClaimToFrontmatter(claim *domain.IdeaClaim) *ideaClaimFrontmatter {
	if claim == nil {
		return nil
	}
	return &ideaClaimFrontmatter{
		Session: claim.Session, Harness: claim.Harness, Machine: claim.Machine,
		At: formatIdeaTime(&claim.At), From: claim.From,
	}
}

func ideaCompletionToFrontmatter(completion *domain.IdeaCompletion) *ideaCompletionFrontmatter {
	if completion == nil {
		return nil
	}
	return &ideaCompletionFrontmatter{
		Session: completion.Session, Harness: completion.Harness, Commit: completion.Commit,
		By: completion.By, Confirmed: completion.Confirmed,
	}
}

func ideaDeferredToFrontmatter(deferred *domain.IdeaDeferred) *ideaDeferredFrontmatter {
	if deferred == nil {
		return nil
	}
	return &ideaDeferredFrontmatter{
		Session: deferred.Session, Harness: deferred.Harness, Why: deferred.Why,
		Seen: deferred.Seen, LastSeenAt: formatIdeaTime(&deferred.LastSeenAt),
	}
}

// ideaBacklogFromFrontmatter parses the three optional backlog keys. A
// malformed instant is a problem like any other unreadable idea field.
func ideaBacklogFromFrontmatter(frontmatter ideaFrontmatter) (*domain.IdeaClaim, *domain.IdeaCompletion, *domain.IdeaDeferred, error) {
	var claim *domain.IdeaClaim
	if raw := frontmatter.Claim; raw != nil {
		at, err := parseIdeaBacklogTime("idea.claim.at", raw.At)
		if err != nil {
			return nil, nil, nil, err
		}
		claim = &domain.IdeaClaim{
			Session: strings.TrimSpace(raw.Session), Harness: strings.TrimSpace(raw.Harness),
			Machine: strings.TrimSpace(raw.Machine), At: at, From: raw.From,
		}
	}
	var completion *domain.IdeaCompletion
	if raw := frontmatter.Completion; raw != nil {
		completion = &domain.IdeaCompletion{
			Session: strings.TrimSpace(raw.Session), Harness: strings.TrimSpace(raw.Harness),
			Commit: strings.TrimSpace(raw.Commit), By: raw.By, Confirmed: raw.Confirmed,
		}
	}
	var deferred *domain.IdeaDeferred
	if raw := frontmatter.Deferred; raw != nil {
		lastSeen, err := parseIdeaBacklogTime("idea.deferred.last_seen_at", raw.LastSeenAt)
		if err != nil {
			return nil, nil, nil, err
		}
		deferred = &domain.IdeaDeferred{
			Session: strings.TrimSpace(raw.Session), Harness: strings.TrimSpace(raw.Harness),
			Why: raw.Why, Seen: raw.Seen, LastSeenAt: lastSeen,
		}
	}
	return claim, completion, deferred, nil
}

func parseIdeaBacklogTime(field, raw string) (time.Time, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, domain.NewValidationError(field, fmt.Sprintf("%q is not an RFC3339 timestamp", raw))
	}
	return at.UTC(), nil
}
