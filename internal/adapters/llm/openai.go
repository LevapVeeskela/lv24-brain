package llm

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// openAICompatible talks to POST {base_url}/chat/completions.
type openAICompatible struct {
	target string
	model  string
	apiKey string
	sender sender
}

type openAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIResponseFormat struct {
	Type string `json:"type"`
}

type openAIRequest struct {
	Model          string                `json:"model"`
	Messages       []openAIMessage       `json:"messages"`
	MaxTokens      int                   `json:"max_tokens"`
	ResponseFormat *openAIResponseFormat `json:"response_format,omitempty"`
}

type openAIResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
			Refusal json.RawMessage `json:"refusal"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

type openAIErrorBody struct {
	Error struct {
		Type json.RawMessage `json:"type"`
		Code json.RawMessage `json:"code"`
	} `json:"error"`
}

// Generate implements ports.TextGenerator.
func (a *openAICompatible) Generate(ctx context.Context, req ports.TextRequest) (ports.TextResponse, error) {
	if err := checkRequest(req); err != nil {
		return ports.TextResponse{}, err
	}
	body, err := json.Marshal(a.request(req))
	if err != nil {
		return ports.TextResponse{}, blocked("could not encode the provider request")
	}
	got, err := a.sender.post(ctx, a.target, a.headers(), body, openAIErrorToken, req)
	if err != nil {
		return ports.TextResponse{}, err
	}
	return a.decode(got)
}

func (a *openAICompatible) request(req ports.TextRequest) openAIRequest {
	messages := make([]openAIMessage, 0, 2)
	if req.System != "" {
		messages = append(messages, openAIMessage{Role: "system", Content: req.System})
	}
	messages = append(messages, openAIMessage{Role: "user", Content: req.Prompt})
	out := openAIRequest{Model: a.model, Messages: messages, MaxTokens: outputLimit(req.MaxOutputTokens)}
	if req.JSON {
		out.ResponseFormat = &openAIResponseFormat{Type: "json_object"}
	}
	return out
}

func (a *openAICompatible) headers() http.Header {
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")
	if a.apiKey != "" {
		headers.Set("Authorization", "Bearer "+a.apiKey)
	}
	return headers
}

func (a *openAICompatible) decode(got answer) (ports.TextResponse, error) {
	var envelope openAIResponse
	if err := json.Unmarshal(got.body, &envelope); err != nil || len(envelope.Choices) == 0 {
		return ports.TextResponse{}, badResponse(got.status, "response is not a chat completion")
	}
	choice := envelope.Choices[0]
	if choice.FinishReason == "content_filter" {
		return ports.TextResponse{}, refusedAnswer(got.status, "provider filtered the answer (content_filter)")
	}
	if refusal, ok := messageText(choice.Message.Refusal); !ok || refusal != "" {
		return ports.TextResponse{}, refusedAnswer(got.status, "provider declined the request (refusal)")
	}
	text, ok := messageText(choice.Message.Content)
	if !ok {
		return ports.TextResponse{}, badResponse(got.status, "chat completion content is not text")
	}
	return ports.TextResponse{
		Text:         text,
		Model:        modelOr(envelope.Model, a.model),
		InputTokens:  envelope.Usage.PromptTokens,
		OutputTokens: envelope.Usage.CompletionTokens,
		Truncated:    choice.FinishReason == "length",
	}, nil
}

// messageText accepts a JSON string or null (an empty answer).
func messageText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", true
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", false
	}
	return text, true
}

func openAIErrorToken(data []byte) string {
	var body openAIErrorBody
	if json.Unmarshal(data, &body) != nil {
		return ""
	}
	if code := stringToken(body.Error.Code); safeToken(code) != "" {
		return code
	}
	return stringToken(body.Error.Type)
}

func modelOr(reported, configured string) string {
	if reported != "" {
		return reported
	}
	return configured
}
