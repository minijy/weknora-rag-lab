// Package llm defines a simple interface for LLM operations used by the
// query expansion module. It wraps the chat.Chat interface to provide
// a simpler Generate() method for single-prompt operations.
package llm

import (
	"context"
	"fmt"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

// Response represents an LLM generation response.
type Response struct {
	Text string
}

// LLM defines the interface for LLM operations.
type LLM interface {
	// Generate runs a single prompt and returns the response text.
	Generate(ctx context.Context, prompt string) (*Response, error)
	GetModelName() string
	GetModelID() string
}

// llmWrapper wraps chat.Chat to implement the LLM interface.
type llmWrapper struct {
	chatModel chat.Chat
}

// Generate implements LLM.Generate by wrapping chat.Chat.
func (w *llmWrapper) Generate(ctx context.Context, prompt string) (*Response, error) {
	response, err := w.chatModel.Chat(ctx, []chat.Message{
		{Role: "user", Content: prompt},
	}, &chat.ChatOptions{
		Temperature: 0.3,
	})
	if err != nil {
		return nil, fmt.Errorf("llm generate failed: %w", err)
	}

	// Extract text from response
	text := response.Content

	return &Response{Text: text}, nil
}

// GetModelName implements LLM.GetModelName.
func (w *llmWrapper) GetModelName() string {
	return w.chatModel.GetModelName()
}

// GetModelID implements LLM.GetModelID.
func (w *llmWrapper) GetModelID() string {
	return w.chatModel.GetModelID()
}

// NewLLM creates a new LLM instance from a chat.Chat model.
func NewLLM(chatModel chat.Chat) (LLM, error) {
	if chatModel == nil {
		return nil, fmt.Errorf("chat model is nil")
	}
	return &llmWrapper{chatModel: chatModel}, nil
}

// ChatResponse is a type alias for types.ChatResponse to maintain compatibility.
type ChatResponse = types.ChatResponse
