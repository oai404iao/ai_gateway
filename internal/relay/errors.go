package relay

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/billing"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/policy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

func reject(w http.ResponseWriter, e *ws.Error) { e.WriteHTTP(w) }

func failure(status int, code, param, message string) *ws.Error {
	return &ws.Error{Status: status, Code: code, Param: param, Message: message}
}

func problem(code string) *ws.Error {
	switch code {
	case "gateway_busy":
		return ws.GatewayBusy()
	case "permission_denied":
		return failure(403, code, "", "This API key cannot proxy this request.")
	case "configuration_unavailable":
		return failure(503, code, "", "Configuration is temporarily unavailable.")
	case "invalid_api_key":
		return failure(401, code, "", "Invalid or missing API key.")
	case "session_id_required":
		return failure(400, code, "session_id", "A stable session ID is required for this request.")
	case "session_channel_unavailable":
		return failure(409, code, "", "The channel bound to this session cannot handle this request. Please start a new session.")
	case "session_route_busy":
		return failure(409, code, "", "Session routing is busy. Retry this session later.")
	case "session_routing_unavailable":
		return failure(503, code, "", "Session routing is temporarily unavailable.")
	case "session_identity_mapping_unavailable":
		return failure(503, code, "", "Session identity mapping is temporarily unavailable.")
	case "invalid_session_id":
		return failure(400, code, "session_id", "Session ID is invalid or conflicting.")
	case "model_not_found":
		return failure(404, code, "", "The requested model does not exist or is unavailable.")
	case "previous_response_not_found":
		return failure(404, code, "", "Previous response was not found. Retrying the full request.")
	case "request_body_timeout":
		return failure(408, code, "body", "Timed out reading the request body.")
	case "request_too_large":
		return failure(413, code, "", "Request body exceeds the configured size limit.")
	case "websocket_message_too_large":
		return failure(413, code, "", "The WebSocket message exceeded the size limit.")
	case "websocket_unavailable":
		return failure(426, code, "", "No available upstream WebSocket route. Use POST /v1/responses over HTTP instead.")
	case "rate_limit_exceeded":
		return failure(429, code, "", "Request rate limit exceeded.")
	case "concurrent_limit_exceeded":
		return failure(429, code, "", "Concurrent request limit exceeded.")
	case "insufficient_quota":
		return failure(429, code, "", "Quota has been exhausted.")
	case "upstream_unavailable":
		return failure(502, code, "", "The selected upstream channel could not be reached.")
	case "upstream_content_encoding_unsupported":
		return failure(502, code, "", "The upstream response used an unsupported content encoding.")
	case "response_transform_failed":
		return failure(502, code, "", "Upstream response transform could not be applied.")
	case "no_healthy_channel":
		return failure(503, code, "", "No healthy upstream channel is currently available for this model.")
	case "accounting_unavailable":
		return failure(503, code, "", "Accounting is temporarily unavailable.")
	case "image_body_spool_unavailable":
		return failure(503, code, "body", "Images edit request storage is temporarily unavailable.")
	case "transport_timeout":
		return failure(504, code, "", "The gateway transport timed out.")
	case "upstream_upload_timeout":
		return failure(504, code, "", "The request upload to the upstream channel stalled.")
	case "response_header_timeout":
		return failure(504, code, "", "The selected upstream channel did not return response headers in time.")
	case "connect_timeout":
		return failure(504, code, "", "The selected upstream channel could not be connected in time.")
	default:
		return failure(500, "gateway_error", "", "Request failed.")
	}
}

func (s *Service) admit(k *routing.Key, op string, size int64) (*routing.Input, func(), *ws.Error) {
	if s.Runtime.Stopped() {
		return nil, nil, ws.ShuttingDown()
	}
	input, release, code, after := s.State.AdmitInput(k, op, size)
	if code == "" {
		return input, release, nil
	}
	e := problem(code)
	e.RetryAfter = after
	return nil, nil, e
}

func unknownModel(model string) *ws.Error {
	return failure(404, "model_not_found", "model", fmt.Sprintf("The model `%s` does not exist or is unavailable.", model))
}

func unsupportedTier(model, requested string, advanced billing.Advanced) *ws.Error {
	if requested == "" {
		requested = "default"
	}
	supported := strings.Join(advanced.SupportedServiceTiers(), ", ")
	if supported == "" {
		supported = "none"
	}
	return failure(400, "unsupported_service_tier", "service_tier", fmt.Sprintf("Service tier `%s` is not supported for model `%s`. Supported service tiers: %s.", requested, model, supported))
}

func invalidRequest(err error) *ws.Error {
	switch err {
	case policy.ErrModel:
		return failure(400, "invalid_request", "model", "Request body must contain a string model.")
	case policy.ErrEmptyModel:
		return failure(400, "invalid_request", "model", "Request body must contain a non-empty model.")
	case policy.ErrLongModel:
		return failure(400, "invalid_request", "model", "Request model exceeds the supported length.")
	case policy.ErrImageStream:
		return failure(400, "image_streaming_unsupported", "stream", "Image API streaming is not supported yet.")
	default:
		return failure(400, "invalid_request", "body", "Request body must be a JSON object.")
	}
}

func imageError(err error) *ws.Error {
	switch err {
	case body.ErrTooLarge:
		return failure(413, "request_too_large", "body", "Images edit request body exceeds the configured size limit.")
	case body.ErrFileTooLarge:
		return failure(413, "image_edit_file_too_large", "image", "An Images edit file exceeds the configured size limit.")
	case body.ErrFieldTooLarge:
		return failure(413, "image_edit_field_too_large", "body", "Images edit text fields exceed the supported size limits.")
	case body.ErrUnsupported:
		return failure(415, "image_edit_content_type_unsupported", "content_type", "Images edits require multipart/form-data with a valid boundary.")
	case body.ErrEncoding:
		return failure(415, "image_edit_content_encoding_unsupported", "content_encoding", "Images edits do not support encoded request bodies.")
	case body.ErrTooManyFields:
		return failure(400, "image_edit_too_many_fields", "body", "Images edit multipart body contains too many fields.")
	case body.ErrLongName:
		return failure(400, "image_edit_field_name_too_long", "body", "Images edit multipart field name is too long.")
	case body.ErrLongFilename:
		return failure(400, "image_edit_file_name_too_long", "image", "Images edit multipart file name is too long.")
	case body.ErrFileField:
		return failure(400, "image_edit_file_field_unsupported", "body", "Images edit file fields must be named image, image[], or mask.")
	case body.ErrTooManyImages:
		return failure(400, "image_edit_too_many_images", "image", "Images edits support at most 16 input images.")
	case body.ErrTooManyMasks:
		return failure(400, "image_edit_too_many_masks", "mask", "Images edits support at most one mask.")
	case body.ErrMissingImage:
		return failure(400, "image_edit_image_required", "image", "Images edit request must contain at least one image.")
	case body.ErrDuplicateModel:
		return failure(400, "image_edit_duplicate_model", "model", "Images edit request must contain exactly one model field.")
	case body.ErrModeration:
		return failure(400, "request_body_field_value_unsupported", "body", "The client request body field `moderation` has an unsupported value for `images_edit`.")
	case policy.ErrModel, policy.ErrEmptyModel, policy.ErrLongModel, policy.ErrImageStream:
		return invalidRequest(err)
	}
	if errors.Is(err, body.ErrStorage) {
		return problem("image_body_spool_unavailable")
	}
	return failure(400, "image_edit_multipart_invalid", "body", "Images edit multipart body could not be read.")
}

func dispatchError(err error, expired bool) *ws.Error {
	if errors.Is(err, body.ErrStorage) {
		return imageError(err)
	}
	var p *ws.Error
	if errors.As(err, &p) {
		return p
	}
	if errors.Is(err, transport.ErrUploadTimeout) {
		return problem("upstream_upload_timeout")
	}
	if errors.Is(err, transport.ErrHeaderTimeout) {
		return problem("response_header_timeout")
	}
	var n net.Error
	if expired || (errors.As(err, &n) && n.Timeout()) {
		if errors.Is(err, transport.ErrConnection) {
			return problem("connect_timeout")
		}
		return problem("transport_timeout")
	}
	return problem("upstream_unavailable")
}
