// Package protocol describes wire formats independently of provider credentials and transport.
package protocol

import (
	"net/http"
	"slices"
)

type Format string

const (
	Chat      Format = "open_ai_chat_completions"
	Responses Format = "open_ai_responses"
	Images    Format = "open_ai_images"
	Anthropic Format = "anthropic_messages"
	Gemini    Format = "gemini_generate_content"
)

func ForOperation(operation string) Format {
	switch operation {
	case "chat_completion":
		return Chat
	case "images_generation", "images_edit":
		return Images
	case "responses", "responses-ws", "web_search":
		return Responses
	case "anthropic_messages":
		return Anthropic
	case "gemini_generate_content":
		return Gemini
	}
	return ""
}

func (f Format) Valid() bool {
	switch f {
	case Chat, Responses, Images, Anthropic, Gemini:
		return true
	}
	return false
}

func (f Format) DefaultHeaders(h http.Header) {
	if f == Anthropic && h.Get("Anthropic-Version") == "" {
		h.Set("Anthropic-Version", "2023-06-01")
	}
}

const geminiChunk = "generateContent.chunk"

func (f Format) SupportsEvent(name string) bool {
	switch f {
	case Chat:
		return name == "chat.completion.chunk"
	case Responses:
		return slices.Contains([]string{"response.output_text.delta", "response.refusal.delta", "response.function_call_arguments.delta", "response.output_text.done", "response.completed"}, name)
	case Anthropic:
		return slices.Contains([]string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}, name)
	case Gemini:
		return name == geminiChunk
	}
	return false
}

func (f Format) EventSelector(data map[string]any, envelope *string) string {
	switch f {
	case Chat:
		if envelope != nil && *envelope != "" {
			return ""
		}
		name, _ := data["object"].(string)
		return name
	case Responses, Anthropic:
		name, _ := data["type"].(string)
		if envelope != nil && *envelope != name {
			return ""
		}
		return name
	case Gemini:
		if data["error"] != nil || envelope != nil && *envelope != "" && *envelope != geminiChunk {
			return ""
		}
		if name, ok := data["type"]; ok {
			if name == geminiChunk {
				return geminiChunk
			}
			return ""
		}
		// Native GenerateContentResponse frames have neither an event name nor a type.
		if _, ok := data["candidates"].([]any); ok {
			return geminiChunk
		}
		for _, key := range []string{"usageMetadata", "usage_metadata", "promptFeedback", "prompt_feedback"} {
			if _, ok := data[key].(map[string]any); ok {
				return geminiChunk
			}
		}
	}
	return ""
}
