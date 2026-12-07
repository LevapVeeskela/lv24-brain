package dataset

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Line shapes of spec S6 §5. Field order is fixed by the struct order, map
// keys are sorted by encoding/json, so a line is deterministic.

type chatLine struct {
	Messages []domain.DatasetMessage `json:"messages"`
	Meta     map[string]string       `json:"meta"`
}

type alpacaLine struct {
	Instruction string `json:"instruction"`
	Input       string `json:"input"`
	Output      string `json:"output"`
}

type shareGPTTurn struct {
	From  string `json:"from"`
	Value string `json:"value"`
}

type shareGPTLine struct {
	Conversations []shareGPTTurn `json:"conversations"`
}

type dpoLine struct {
	Prompt   string `json:"prompt"`
	Chosen   string `json:"chosen"`
	Rejected string `json:"rejected"`
}

type tripletLine struct {
	Query     string   `json:"query"`
	Positive  string   `json:"positive"`
	Negatives []string `json:"negatives"`
}

// renderLine renders one scrubbed example in a format, with a trailing
// newline. The format must support the shape (Build checks it first).
func renderLine(format domain.DatasetFormat, shape domain.DatasetShape, e domain.DatasetExample) ([]byte, error) {
	var v any
	switch format {
	case domain.DatasetFormatChat:
		v = chatLine{Messages: chatMessages(shape, e), Meta: e.Meta}
	case domain.DatasetFormatAlpaca:
		v = alpacaLine{Instruction: joinSystem(e.System, e.Instruction), Input: e.Input, Output: e.Output}
	case domain.DatasetFormatShareGPT:
		v = shareGPTLine{Conversations: shareGPTTurns(chatMessages(shape, e))}
	case domain.DatasetFormatDPO:
		v = dpoLine{Prompt: e.Prompt, Chosen: e.Chosen, Rejected: e.Rejected}
	case domain.DatasetFormatTriplets:
		negatives := e.Negatives
		if negatives == nil {
			negatives = []string{}
		}
		v = tripletLine{Query: e.Query, Positive: e.Positive, Negatives: negatives}
	default:
		return nil, fmt.Errorf("dataset: unknown format %q", format)
	}
	return encodeLine(v)
}

// encodeLine writes compact JSON without HTML escaping, so placeholders
// ("<EMAIL_1>") read as written, followed by a newline.
func encodeLine(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// chatMessages turns an instruction into system, user and assistant turns:
// the user turn is the instruction, then a blank line and the input when
// there is one. A conversation is returned as is.
func chatMessages(shape domain.DatasetShape, e domain.DatasetExample) []domain.DatasetMessage {
	if shape == domain.DatasetShapeConversation {
		return e.Messages
	}
	var out []domain.DatasetMessage
	if e.System != "" {
		out = append(out, domain.DatasetMessage{Role: domain.DatasetRoleSystem, Content: e.System})
	}
	user := e.Instruction
	if e.Input != "" {
		user += "\n\n" + e.Input
	}
	out = append(out, domain.DatasetMessage{Role: domain.DatasetRoleUser, Content: user},
		domain.DatasetMessage{Role: domain.DatasetRoleAssistant, Content: e.Output})
	return out
}

// shareGPTTurns maps chat turns to ShareGPT, whose line shape has only human
// and gpt turns: a system turn is folded into the first human turn.
func shareGPTTurns(messages []domain.DatasetMessage) []shareGPTTurn {
	out := make([]shareGPTTurn, 0, len(messages))
	system := ""
	for _, m := range messages {
		switch m.Role {
		case domain.DatasetRoleSystem:
			system = m.Content
		case domain.DatasetRoleUser:
			out = append(out, shareGPTTurn{From: "human", Value: joinSystem(system, m.Content)})
			system = ""
		default:
			out = append(out, shareGPTTurn{From: "gpt", Value: m.Content})
		}
	}
	return out
}

func joinSystem(system, text string) string {
	if system == "" {
		return text
	}
	return system + "\n\n" + text
}
