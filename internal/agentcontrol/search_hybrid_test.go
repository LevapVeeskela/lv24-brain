package agentcontrol

import (
	"context"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/localapi"
	"github.com/levapveeskela/lv24-brain/internal/app"
)

// noticeSearchApp answers every search with the notice of its project and
// records the options it received.
type noticeSearchApp struct {
	MemoryApp
	notices map[string]string
	options []app.SearchOptions
}

func (n *noticeSearchApp) SearchWithReport(_ context.Context, opts app.SearchOptions) (app.SearchReport, error) {
	n.options = append(n.options, opts)
	return app.SearchReport{Notice: n.notices[opts.ProjectID]}, nil
}

func TestLocalSearchFollowsSettingAndJoinsDistinctNotices(t *testing.T) {
	// Arrange
	fallback := app.HybridFallbackNotice(app.HybridFallbackEmbedderTimeout)
	fake := &noticeSearchApp{notices: map[string]string{
		"alpha": fallback,
		"beta":  fallback + "; index refresh running",
		"gamma": "",
	}}
	service := newMemoryService(fake, time.Now)

	// Act
	result, err := service.Search(context.Background(), localapi.SearchQuery{
		Text: "deploy", AllProjects: true, ProjectIDs: []string{"alpha", "beta", "gamma"}, Limit: 10,
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := fallback + "; index refresh running"; result.Notice != want {
		t.Fatalf("notice = %q, want %q", result.Notice, want)
	}
	if len(fake.options) != 3 {
		t.Fatalf("searches = %d, want 3", len(fake.options))
	}
	for _, opts := range fake.options {
		if opts.Hybrid != app.SearchHybridConfig {
			t.Fatalf("GET /v1/search mode = %v, want SearchHybridConfig", opts.Hybrid)
		}
	}
}

func TestJoinDistinctNotice(t *testing.T) {
	cases := []struct{ current, extra, want string }{
		{"", "", ""},
		{"", "a", "a"},
		{"a", "a", "a"},
		{"a", "b; a", "a; b"},
		{"a; b", " c ", "a; b; c"},
	}
	for _, tc := range cases {
		if got := joinDistinctNotice(tc.current, tc.extra); got != tc.want {
			t.Fatalf("joinDistinctNotice(%q, %q) = %q, want %q", tc.current, tc.extra, got, tc.want)
		}
	}
}
