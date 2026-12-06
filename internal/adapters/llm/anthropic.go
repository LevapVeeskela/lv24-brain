package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// anthropicVersion is the anthropic-version header value: the current
// Messages API version. It rejects temperature, top_p and top_k, which this
// adapter never sends.
const anthropicVersion = "2026-10-21"

// anthropicMessages talks to the Messages API, POST {base}/v1/messages.
type anthropicMessages struct {
	target string
	model  string
	apiKey string
	sender sender
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens"`
	System    string             `json:"system,omitempty"`
	Messages  []anthropicMessage `json:"messages"`
}

type anthropicResponse struct {
	Model   string `json:"model"`
	Content *[]struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

type anthropicErrorBody struct {
	Error struct {
		Type json.RawMessage `json:"type"`
	} `json:"error"`
}

// anthropicPath maps the configured base_url to the messages path: a root
// such as https://api.anthropic.com gets /v1/messages, a root that already
// ends in /v1 gets /messages.
func anthropicPath(base endpoint) string {
	if strings.HasSuffix(strings.TrimRight(base.base.Base.Path, "/"), "/v1") {
		return base.withPath("/messages")
	}
	return base.withPath("/v1/messages")
}

// Generate implements ports.TextGenerator. TextRequest.JSON is a no-op here:
// the API's structured output needs a JSON schema, and adding one or a
// prefill would alter what is sent.
func (a *anthropicMessages) Generate(ctx context.Context, req ports.TextRequest) (ports.TextResponse, error) {
	if err := checkRequest(req); err != nil {
		return ports.TextResponse{}, err
	}
	body, err := json.Marshal(anthropicRequest{
		Model:     a.model,
		MaxTokens: outputLimit(req.MaxOutputTokens),
		System:    req.System,
		Messages:  []anthropicMessage{{Role: "user", Content: req.Prompt}},
	})
	if err != nil {
		return ports.TextResponse{}, blocked("could not encode the provider request")
	}
	got, err := a.sender.post(ctx, a.target, a.headers(), body, anthropicErrorToken, req)
	if err != nil {
		return ports.TextResponse{}, err
	}
	return a.decode(got)
}

func (a *anthropicMessages) headers() http.Header {
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")
	headers.Set("x-api-key", a.apiKey)
	headers.Set("anthropic-version", anthropicVersion)
	return headers
}

func (a *anthropicMessages) decode(got answer) (ports.TextResponse, error) {
	var envelope anthropicResponse
	if err := json.Unmarshal(got.body, &envelope); err != nil || envelope.Content == nil {
		return ports.TextResponse{}, badResponse(got.status, "response is not a message")
	}
	if envelope.StopReason == "refusal" {
		return ports.TextResponse{}, refusedAnswer(got.status, "provider declined the request (refusal)")
	}
	var text strings.Builder
	for _, block := range *envelope.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	return ports.TextResponse{
		Text:         text.String(),
		Model:        modelOr(envelope.Model, a.model),
		InputTokens:  envelope.Usage.InputTokens,
		OutputTokens: envelope.Usage.OutputTokens,
		Truncated:    envelope.StopReason == "max_tokens" || envelope.StopReason == "model_context_window_exceeded",
	}, nil
}

func anthropicErrorToken(data []byte) string {
	var body anthropicErrorBody
	if json.Unmarshal(data, &body) != nil {
		return ""
	}
	return stringToken(body.Error.Type)
}
