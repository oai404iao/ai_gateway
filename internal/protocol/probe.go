package protocol

func Probe(operation, model, prompt string, stream bool) (path string, body map[string]any) {
	body = map[string]any{"model": model, "stream": stream}
	switch operation {
	case "responses":
		path = "/v1/responses"
		body["input"] = prompt
	case "chat_completion", "anthropic_messages":
		path = "/v1/chat/completions"
		if operation == "anthropic_messages" {
			path = "/v1/messages"
			body["max_tokens"] = 16
		}
		body["messages"] = []map[string]string{{"role": "user", "content": prompt}}
	case "gemini_generate_content":
		if !validGeminiID(model) {
			return "", nil
		}
		path = geminiModelsPath + "/" + model + ":generateContent"
		body = map[string]any{"contents": []map[string]any{{"role": "user", "parts": []map[string]string{{"text": prompt}}}}}
	default:
		return "", nil
	}
	return path, body
}
