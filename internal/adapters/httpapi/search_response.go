package httpapi

import (
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// searchHitResponse is one GET /v1/search hit as openapi.json's SearchHit
// documents it. ports.Hit has no JSON tags and the CLI's --json output
// encodes it with the Go field names, so the server keeps its own DTO.
// Every key is the camelCase form of a ports.Hit field: encoding/json
// matches keys case-insensitively, so httpclient (and released CLIs), which
// decode into ports.Hit, read both this shape and the older PascalCase one.
type searchHitResponse struct {
	ID           string                 `json:"id"`
	ProjectID    string                 `json:"projectId"`
	Kind         string                 `json:"kind"`
	Title        string                 `json:"title"`
	Snippet      string                 `json:"snippet"`
	Score        float64                `json:"score"`
	ValidFrom    *time.Time             `json:"validFrom,omitempty"`
	ValidTo      *time.Time             `json:"validTo,omitempty"`
	SupersededBy string                 `json:"supersededBy,omitempty"`
	Status       string                 `json:"status,omitempty"`
	Priority     string                 `json:"priority,omitempty"`
	DueAt        *time.Time             `json:"dueAt,omitempty"`
	DueDate      string                 `json:"dueDate,omitempty"`
	Subtype      string                 `json:"subtype,omitempty"`
	Scope        string                 `json:"scope,omitempty"`
	TopicKey     string                 `json:"topicKey,omitempty"`
	Occurrences  int                    `json:"occurrences,omitempty"`
	Polarity     string                 `json:"polarity,omitempty"`
	HelpfulUp    int                    `json:"helpfulUp,omitempty"`
	HelpfulDown  int                    `json:"helpfulDown,omitempty"`
	UpdatedAt    *time.Time             `json:"updatedAt,omitempty"`
	Body         string                 `json:"body,omitempty"`
	ContentHash  string                 `json:"contentHash,omitempty"`
	Tier         string                 `json:"tier,omitempty"`
	MatchReasons []string               `json:"matchReasons,omitempty"`
	Explain      *searchExplainResponse `json:"explain,omitempty"`
}

// searchExplainResponse is ports.Explain with documented keys.
type searchExplainResponse struct {
	BM25       float64                `json:"bm25"`
	Recency    float64                `json:"recency"`
	Importance float64                `json:"importance"`
	Pin        float64                `json:"pin"`
	Link       float64                `json:"link"`
	Hybrid     *searchHybridExplained `json:"hybrid,omitempty"`
}

// searchHybridExplained is ports.HybridExplain with documented keys.
type searchHybridExplained struct {
	Fusion      float64 `json:"fusion"`
	LexicalRank int     `json:"lexicalRank"`
	VectorRank  int     `json:"vectorRank"`
	Cosine      float64 `json:"cosine"`
}

// searchHitsResponse converts store hits to the documented response shape.
func searchHitsResponse(hits []ports.Hit) []searchHitResponse {
	out := make([]searchHitResponse, 0, len(hits))
	for _, hit := range hits {
		out = append(out, newSearchHitResponse(hit))
	}
	return out
}

func newSearchHitResponse(hit ports.Hit) searchHitResponse {
	return searchHitResponse{
		ID:           hit.ID,
		ProjectID:    hit.ProjectID,
		Kind:         hit.Kind,
		Title:        hit.Title,
		Snippet:      hit.Snippet,
		Score:        hit.Score,
		ValidFrom:    optionalTime(hit.ValidFrom),
		ValidTo:      optionalTime(hit.ValidTo),
		SupersededBy: hit.SupersededBy,
		Status:       hit.Status,
		Priority:     hit.Priority,
		DueAt:        optionalTime(hit.DueAt),
		DueDate:      hit.DueDate,
		Subtype:      hit.Subtype,
		Scope:        hit.Scope,
		TopicKey:     hit.TopicKey,
		Occurrences:  hit.Occurrences,
		Polarity:     hit.Polarity,
		HelpfulUp:    hit.HelpfulUp,
		HelpfulDown:  hit.HelpfulDown,
		UpdatedAt:    optionalTime(hit.UpdatedAt),
		Body:         hit.Body,
		ContentHash:  hit.ContentHash,
		Tier:         hit.Tier,
		MatchReasons: hit.MatchReasons,
		Explain:      newSearchExplainResponse(hit.Explain),
	}
}

func newSearchExplainResponse(explain *ports.Explain) *searchExplainResponse {
	if explain == nil {
		return nil
	}
	out := &searchExplainResponse{
		BM25: explain.BM25, Recency: explain.Recency, Importance: explain.Importance, Pin: explain.Pin, Link: explain.Link,
	}
	if explain.Hybrid != nil {
		out.Hybrid = &searchHybridExplained{
			Fusion: explain.Hybrid.Fusion, LexicalRank: explain.Hybrid.LexicalRank,
			VectorRank: explain.Hybrid.VectorRank, Cosine: explain.Hybrid.Cosine,
		}
	}
	return out
}

// optionalTime is nil for the zero instant, so an unset time is omitted.
func optionalTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}
