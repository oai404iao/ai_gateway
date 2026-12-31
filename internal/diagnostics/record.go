package diagnostics

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"time"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/upstream"
)

type record struct {
	ID               string          `json:"request_id"`
	At               time.Time       `json:"captured_at"`
	Trigger          string          `json:"trigger_kind"`
	Operation        string          `json:"api_operation"`
	TargetOperation  string          `json:"target_operation,omitempty"`
	Dispatch         string          `json:"dispatch,omitempty"`
	Protocol         string          `json:"request_protocol"`
	Outcome          string          `json:"outcome"`
	Client           string          `json:"client_model"`
	Model            string          `json:"upstream_model,omitempty"`
	RequestHeaders   [][2]string     `json:"request_headers,omitempty"`
	Request          string          `json:"request_body,omitempty"`
	RequestBytes     int             `json:"request_body_bytes"`
	RequestTruncated bool            `json:"request_body_truncated"`
	Status           int             `json:"upstream_status,omitempty"`
	Headers          [][2]string     `json:"upstream_headers"`
	Body             string          `json:"upstream_body,omitempty"`
	Encoding         string          `json:"upstream_body_encoding"`
	Total            int64           `json:"upstream_body_bytes"`
	Truncated        bool            `json:"upstream_body_truncated"`
	Frame            string          `json:"terminal_frame,omitempty"`
	Tail             string          `json:"stream_tail,omitempty"`
	Usage            *usage          `json:"usage_diagnostic,omitempty"`
	Lifecycle        json.RawMessage `json:"lifecycle,omitempty"`
}

type usage struct {
	Raw       json.RawMessage `json:"raw_usage"`
	Parsed    *upstream.Usage `json:"parsed_usage"`
	Clamped   bool            `json:"was_clamped"`
	Oversized bool            `json:"oversized_sse_frame"`
}

func (c *Capture) trigger(e ledger.Event, f upstream.Facts) string {
	if c.settings.Capture {
		switch {
		case c.status >= 300:
			return "upstream_http_error"
		case e.Outcome == "failed" && c.stream:
			return "stream_terminal_error"
		case e.Outcome == "failed" || e.Outcome == "rejected":
			return "plugin_or_policy_error"
		case f.OversizedSSEFrame:
			return "oversized_sse_frame"
		case e.Outcome == "succeeded" && e.Usage == nil && e.Operation != "web_search":
			return "succeeded_without_usage"
		case f.UsageClamped:
			return "usage_clamped"
		}
	}
	if c.settings.Full {
		return "completed_upstream_capture"
	}
	return ""
}

func (c *Capture) project(e ledger.Event, request []byte, f upstream.Facts, life json.RawMessage) (record, bool) {
	var trigger string
	if c != nil {
		trigger = c.trigger(e, f)
	}
	if trigger == "" && life == nil {
		return record{}, false
	}
	v := record{ID: e.ID, At: time.Now().UTC(), Trigger: trigger, Operation: e.Operation, TargetOperation: e.TargetOperation, Dispatch: e.Dispatch, Protocol: e.Protocol, Outcome: e.Outcome, Client: e.ClientModel, Model: e.UpstreamModel, Encoding: "utf8", Lifecycle: life}
	if trigger == "" {
		v.Trigger = "lifecycle"
		v.Headers = [][2]string{}
		v.Status = e.UpstreamStatusCode
		return v, true
	}
	v.RequestHeaders = c.requestHeaders
	v.Status, v.Headers, v.Total = c.status, c.headers, c.total
	v.Truncated = c.total > int64(len(c.body))
	v.Frame = f.TerminalFrame
	if len(c.lastWS) > 0 {
		v.Frame = string(c.lastWS)
	}
	if utf8.Valid(c.body) {
		v.Body = string(c.body)
	} else {
		v.Body = base64.StdEncoding.EncodeToString(c.body)
		v.Encoding = "base64"
	}
	if len(request) > 0 {
		v.RequestBytes = len(request)
		v.RequestTruncated = len(request) > c.settings.MaxBody
		v.Request = string(request[:min(len(request), c.settings.MaxBody)])
	}
	if len(c.tail) > 0 {
		v.Tail = string(bytes.Join([][]byte{c.tail[c.offset:], c.tail[:c.offset]}, nil))
	}
	if f.Usage != nil || f.RawUsage != nil || f.UsageClamped || f.OversizedSSEFrame || trigger == "succeeded_without_usage" {
		v.Usage = &usage{Raw: f.RawUsage, Parsed: f.Usage, Clamped: f.UsageClamped, Oversized: f.OversizedSSEFrame}
	}
	return v, true
}
