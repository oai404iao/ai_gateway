package upstream

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"strings"
)

func heartbeat(kind string) bool {
	switch kind {
	case "ping", "heartbeat", "keepalive", "keep-alive":
		return true
	}
	return false
}

func failedStatus(m object) bool {
	switch m["status"] {
	case "failed", "incomplete", "cancelled", "canceled":
		return true
	}
	return false
}

func failedKind(kind string) bool {
	switch kind {
	case "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		return true
	}
	return false
}

func hasText(v any) bool { s, _ := v.(string); return s != "" }

func (o *Observer) generated(m object, kind string) bool {
	switch kind {
	case "response.output_text.delta", "response.reasoning_text.delta", "response.refusal.delta", "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		return hasText(m["delta"])
	case "response.output_item.added":
		item, _ := m["item"].(object)
		return (item["type"] == "function_call" || item["type"] == "custom_tool_call") && hasText(item["name"])
	case "content_block_delta":
		delta, _ := m["delta"].(object)
		return hasText(delta["text"]) || hasText(delta["partial_json"]) || hasText(delta["thinking"])
	}
	choices, _ := m["choices"].([]any)
	for _, v := range choices {
		choice, _ := v.(object)
		delta, _ := choice["delta"].(object)
		event, _ := choice["server_tool_event"].(object)
		if o.format == chat && (hasText(delta["reasoning_content"]) || event["type"] == "call_started") {
			return true
		}
		call, _ := delta["function_call"].(object)
		if hasText(delta["content"]) || hasText(delta["refusal"]) || hasText(call["name"]) || hasText(call["arguments"]) {
			return true
		}
		tools, _ := delta["tool_calls"].([]any)
		for _, tool := range tools {
			t, _ := tool.(object)
			fn, _ := t["function"].(object)
			if hasText(fn["arguments"]) || hasText(fn["name"]) {
				return true
			}
		}
	}
	return false
}

// A refusal can end at EOF, but message_start's output count may be a placeholder.
func refusalWithOutputCount(m object) bool {
	delta, _ := m["delta"].(object)
	details, _ := delta["stop_details"].(object)
	usage, _ := m["usage"].(object)
	return delta["stop_reason"] == "refusal" && details["type"] == "refusal" && usage["output_tokens"] != nil
}

func geminiBlocked(m object) bool {
	if pf, _ := m["promptFeedback"].(object); hasText(pf["blockReason"]) || hasText(pf["block_reason"]) {
		return true
	}
	if pf, _ := m["prompt_feedback"].(object); hasText(pf["blockReason"]) || hasText(pf["block_reason"]) {
		return true
	}
	return false
}

func (o *Observer) disposition(m, response object, kind, eventName string) Disposition {
	if !o.success || (eventName != kind && (eventName == "error" || failedKind(eventName))) {
		return Failed
	}
	explicitError := m["error"] != nil || response["error"] != nil || failedStatus(m) || failedStatus(response)
	if o.sse && o.Classify != nil {
		d := o.Classify(m)
		// Providers may distinguish advisory error events and acknowledged interruptions.
		if kind == "error" || kind == "response.incomplete" || kind == "response.cancelled" || kind == "response.interrupt.failed" || d == Invalid {
			return d
		}
		if explicitError {
			return Failed
		}
		return d
	}
	if kind == "error" || failedKind(kind) || explicitError {
		return Failed
	}
	if !o.sse {
		if pending(m) || pending(response) || chatChunk(m) || (strings.HasPrefix(kind, "response.") && kind != "response.completed") {
			return Ignore
		}
		return Complete
	}
	if kind == "response.created" || kind == "response.in_progress" {
		return Metadata
	}
	if o.format == responses && (kind == "response.completed" || eventName == "response.completed") {
		return Complete
	}
	if o.format == anthropic && (kind == "message_stop" || eventName == "message_stop") {
		return Complete
	}
	return Ignore
}

func pending(m object) bool { return m["status"] == "in_progress" || m["status"] == "queued" }

func chatChunk(m object) bool {
	choices, _ := m["choices"].([]any)
	for _, item := range choices {
		choice, _ := item.(object)
		if choice["delta"] != nil {
			return true
		}
	}
	return m["object"] == "chat.completion.chunk"
}

const maxChoices = 1024

func (o *Observer) SetChatRequest(body []byte) {
	var request struct {
		N *int64 `json:"n"`
	}
	if json.Unmarshal(body, &request) != nil {
		o.invalidChoices = true
	} else if request.N != nil {
		o.expectedChoices = *request.N
		if o.expectedChoices > 1 && chatWebToolsIgnoreN(body) {
			o.expectedChoices = 1
		}
		o.invalidChoices = o.expectedChoices < 1 || o.expectedChoices > maxChoices
	}
}

func chatWebToolsIgnoreN(body []byte) bool {
	var request struct {
		Tools []struct {
			Type string `json:"type"`
		} `json:"tools"`
	}
	if jsonv2.Unmarshal(body, &request) != nil {
		return false
	}
	for _, tool := range request.Tools {
		if tool.Type == "deepseek_web_search" || tool.Type == "deepseek_read_url" {
			return true
		}
	}
	return false
}

// Single-choice providers may send a summary and [DONE] without a stop chunk.
func (o *Observer) chatComplete() bool {
	return !o.invalidChoices && (o.expectedChoices == 1 || o.facts.ChatFinished)
}

func (o *Observer) observeChoices(m object) {
	raw, present := m["choices"]
	if !present {
		return
	}
	choices, ok := raw.([]any)
	if !ok || int64(len(choices)) > o.expectedChoices {
		o.invalidChoices = true
	}
	if !o.invalidChoices && len(choices) > 0 {
		o.trackChoices(choices)
	}
	o.facts.ChatFinished = !o.invalidChoices && int64(len(o.finishedChoices)) == o.expectedChoices
	if !o.facts.ChatFinished && o.facts.UsageState == "final" && (o.invalidChoices || len(choices) > 0) {
		o.facts.UsageState = "partial"
	}
}

func (o *Observer) trackChoices(choices []any) {
	if o.finishedChoices == nil {
		o.finishedChoices = make(map[int64]bool)
	}
	var seen [maxChoices]bool
	for _, item := range choices {
		choice, _ := item.(object)
		index := token(choice["index"])
		if _, present := choice["index"]; !present && o.expectedChoices == 1 {
			index = 0
		}
		reason, _ := choice["finish_reason"].(string)
		finished := reason != ""
		if choice == nil || index < 0 || index >= o.expectedChoices || seen[index] || o.finishedChoices[index] && (finished || o.expectedChoices > 1) {
			o.invalidChoices = true
			break
		}
		seen[index] = true
		if finished {
			o.finishedChoices[index] = true
			if reason == "aborted" || reason == "insufficient_system_resource" {
				o.chatFailure = reason
			}
		} else {
			delete(o.finishedChoices, index)
		}
	}
}
