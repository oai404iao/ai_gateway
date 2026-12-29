package ws

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

type Error struct {
	Status               int
	Code, Message, Param string
	RetryAfter           int
	PreserveContinuation bool
}

func (e *Error) Error() string { return e.Message }

func publicError(err error) *Error {
	var e *Error
	if errors.As(err, &e) && e.Status >= 400 && e.Status < 600 {
		return e
	}
	return &Error{Status: 500, Code: "gateway_error", Message: "Request failed."}
}

func (e *Error) detail() map[string]any {
	kind := "invalid_request_error"
	switch {
	case e.Status >= 500:
		kind = "api_error"
	case e.Status == 401:
		kind = "authentication_error"
	case e.Status == 403:
		kind = "permission_error"
	case e.Code == "insufficient_quota":
		kind = "insufficient_quota"
	case e.Status == 429:
		kind = "rate_limit_error"
	}
	d := map[string]any{"type": kind, "code": e.Code, "message": e.Message}
	if e.Param != "" {
		d["param"] = e.Param
	}
	return d
}

func (e *Error) Body() map[string]any {
	d := e.detail()
	if e.Param == "" {
		d["param"] = nil
	}
	return map[string]any{"error": d}
}

func (e *Error) WriteHTTP(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	if e.Status == 401 {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	w.WriteHeader(e.Status)
	return json.NewEncoder(w).Encode(e.Body())
}

func (e *Error) payload() map[string]any {
	event := map[string]any{"type": "error", "status": e.Status, "error": e.detail()}
	if e.Code != "previous_response_not_found" {
		headers := map[string]int{}
		if e.RetryAfter > 0 {
			headers["retry-after"] = e.RetryAfter
		}
		event["headers"] = headers
	}
	return event
}

func GatewayBusy() *Error {
	return &Error{Status: 503, Code: "gateway_busy", Message: "The gateway is temporarily busy."}
}

func ShuttingDown() *Error {
	return &Error{Status: 503, Code: "server_shutting_down", Message: "The gateway is shutting down."}
}
