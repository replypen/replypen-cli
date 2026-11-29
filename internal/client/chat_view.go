package client

import (
	"encoding/json"
	"fmt"
)

// ChatSessionView is the server's `view` document of a session read (?view=1): what the person sees now
// and what they can do. The server owns the vocabulary (card kinds, states, move outcomes and targets);
// the CLI only renders it and posts a move back verbatim.
type ChatSessionView struct {
	State       string             `json:"state"`
	ActiveRunID string             `json:"active_run_id,omitempty"`
	LastAnswer  string             `json:"last_answer"`
	LastRunID   string             `json:"last_run_id,omitempty"`
	Questions   *ChatViewQuestions `json:"questions,omitempty"`
	Cards       []ChatViewCard     `json:"cards"`
}

type ChatViewQuestions struct {
	QuestionSetID string             `json:"question_set_id"`
	Questions     []ChatViewQuestion `json:"questions"`
}

type ChatViewQuestion struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Prompt      string `json:"prompt"`
	Placeholder string `json:"placeholder,omitempty"`
	Options     []struct {
		Value string `json:"value"`
		Label string `json:"label"`
	} `json:"options,omitempty"`
}

type ChatViewCard struct {
	Ref       string         `json:"ref"`
	Kind      string         `json:"kind"`
	ID        string         `json:"id"`
	State     string         `json:"state"`
	Open      bool           `json:"open"`
	Summary   string         `json:"summary,omitempty"`
	Hint      string         `json:"hint,omitempty"`
	Busy      bool           `json:"busy,omitempty"`
	Content   map[string]any `json:"content"`
	Moves     []ChatViewMove `json:"moves"`
	MessageID string         `json:"message_id,omitempty"`
}

type ChatViewMove struct {
	Label     string         `json:"label"`
	Outcome   string         `json:"outcome"`
	Method    string         `json:"method"`
	Target    string         `json:"target"`
	Body      map[string]any `json:"body,omitempty"`
	Continues bool           `json:"continues,omitempty"`
	Input     *struct {
		Field    string `json:"field"`
		Required bool   `json:"required,omitempty"`
		Hint     string `json:"hint,omitempty"`
	} `json:"input,omitempty"`
}

// DecodeSessionView pulls the view out of a session read; a server without the view says so.
func DecodeSessionView(raw json.RawMessage) (ChatSessionView, error) {
	var doc struct {
		View *ChatSessionView `json:"view"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ChatSessionView{}, fmt.Errorf("decode chat session: %w", err)
	}
	if doc.View == nil {
		return ChatSessionView{}, fmt.Errorf("this server does not return the session view yet (needs a ReplyPen release with ?view=1)")
	}
	return *doc.View, nil
}
