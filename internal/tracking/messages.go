package tracking

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Conversation content in the OpenTelemetry GenAI message format LaunchDarkly
// renders: [{"role": "...", "parts": [{"type": "text", "content": "..."}]}].
// https://launchdarkly.com/docs/sdk/features/observability-llm-instrumentation#emit-message-content

// Part is one piece of a message.
type Part struct {
	Type      string `json:"type"`
	Content   string `json:"content,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Response  string `json:"response,omitempty"`
}

// Message is one conversation turn.
type Message struct {
	Role         string `json:"role"`
	Parts        []Part `json:"parts"`
	FinishReason string `json:"finish_reason,omitempty"`
}

// Content is what a span records about the conversation.
type Content struct {
	SystemInstructions []Part
	Input              []Message
	Output             []Message
	FinishReasons      []string
	ResponseID         string
}

// openAIMessage covers the chat-completions shapes Kong's llm/v1/chat format uses.
type openAIMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// ParseContent converts Kong's logged request and response payloads (OpenAI
// chat format) into GenAI messages. System and developer messages become
// system instructions; everything else is input, in order.
func ParseContent(requestPayload, responsePayload string) Content {
	var c Content
	var req struct {
		Messages []openAIMessage `json:"messages"`
	}
	if json.Unmarshal([]byte(requestPayload), &req) == nil {
		for _, m := range req.Messages {
			msg := convert(m)
			if m.Role == "system" || m.Role == "developer" {
				c.SystemInstructions = append(c.SystemInstructions, msg.Parts...)
				continue
			}
			if len(msg.Parts) > 0 {
				c.Input = append(c.Input, msg)
			}
		}
	}

	var resp struct {
		ID      string `json:"id"`
		Choices []struct {
			Message      openAIMessage `json:"message"`
			FinishReason string        `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(responsePayload), &resp) == nil {
		c.ResponseID = resp.ID
		for _, ch := range resp.Choices {
			msg := convert(ch.Message)
			if msg.Role == "" {
				msg.Role = "assistant"
			}
			msg.FinishReason = ch.FinishReason
			if ch.FinishReason != "" {
				c.FinishReasons = append(c.FinishReasons, ch.FinishReason)
			}
			if len(msg.Parts) > 0 {
				c.Output = append(c.Output, msg)
			}
		}
	}
	return c
}

func convert(m openAIMessage) Message {
	msg := Message{Role: m.Role}
	if m.Role == "tool" {
		// A tool result answering an earlier tool_call part.
		msg.Parts = append(msg.Parts, Part{Type: "tool_call_response", ID: m.ToolCallID, Response: text(m.Content)})
		return msg
	}
	if t := text(m.Content); t != "" {
		msg.Parts = append(msg.Parts, Part{Type: "text", Content: t})
	}
	for _, tc := range m.ToolCalls {
		msg.Parts = append(msg.Parts, Part{Type: "tool_call", ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
	}
	return msg
}

// text flattens string content or an array of {type:"text", text:"..."} blocks.
func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// DeriveConversationID returns a stable gen_ai.conversation.id for callers
// that send no conversation header: a hash of the caller's LaunchDarkly
// context and the conversation's first user message. Chat clients resend the
// whole transcript each turn, so every turn of one conversation hashes the
// same. Two conversations by the same caller that open with identical text
// would merge; send a conversation header to avoid that.
func DeriveConversationID(fullyQualifiedContextKey string, requestBody []byte) string {
	var req struct {
		Messages []openAIMessage `json:"messages"`
	}
	if json.Unmarshal(requestBody, &req) != nil {
		return ""
	}
	first := ""
	for _, m := range req.Messages {
		if m.Role == "user" {
			first = text(m.Content)
			break
		}
	}
	if first == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fullyQualifiedContextKey + "\x00" + first))
	return "kong-" + hex.EncodeToString(sum[:12])
}
