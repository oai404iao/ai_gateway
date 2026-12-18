package relay_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

func errorServer(t *testing.T, configure func(*routing.Snapshot, *routing.Key)) string {
	t.Helper()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("rejected request reached upstream")
		w.WriteHeader(500)
	}))
	t.Cleanup(mock.Close)
	svc, endpoint := relayFixture(t, t.Context(), "", mock.URL, func(s *routing.Snapshot) {
		for _, route := range s.Routes {
			route.Candidates[0].Connector = "general"
		}
		configure(s, s.Authenticate("local-parity-only"))
	})
	svc.ImageMemory = 1 << 20
	return strings.TrimSuffix(endpoint, "responses")
}

func TestPublicErrorContract(t *testing.T) {
	base := errorServer(t, func(s *routing.Snapshot, k *routing.Key) {
		s.Settings.Limits.File = 4
		s.Routes[[2]string{"responses", "client-model"}].Candidates[0].TokenExpiry = time.Now().Add(-time.Hour)
	})
	const edit = "images/edits"
	const m = "--m\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nclient-model\r\n"
	const image = "--m\r\nContent-Disposition: form-data; name=\"image\"; filename=\"x.png\"\r\n\r\npng\r\n"
	const end = "--m--\r\n"
	for _, tt := range []struct {
		path, body, encoding string
		status               int
		code, param, msg     string
	}{
		{"responses", `{`, "", 400, "invalid_request", "body", "Request body must be a JSON object."},
		{"responses", `{}`, "", 400, "invalid_request", "model", "Request body must contain a string model."},
		{"responses", `{"model":""}`, "", 400, "invalid_request", "model", "Request body must contain a non-empty model."},
		{"responses", `{"model":"unknown"}`, "", 404, "model_not_found", "model", "The model `unknown` does not exist or is unavailable."},
		{"responses", `{"model":"client-model"}`, "", 503, "no_healthy_channel", "", "No healthy upstream channel is currently available for this model."},
		{"responses", `{"model":"client-model","service_tier":"unsupported"}`, "", 400, "unsupported_service_tier", "service_tier", "Service tier `unsupported` is not supported for model `client-model`. Supported service tiers: default."},
		{"responses", `{"model":"client-model","service_tier":false}`, "", 400, "unsupported_service_tier", "service_tier", "Service tier `<invalid>` is not supported for model `client-model`. Supported service tiers: default."},
		{"responses", "bad", "zstd", 400, "request_content_encoding_invalid", "body", "The zstd-compressed Responses request body could not be decoded."},
		{"chat/completions", "bad", "zstd", 415, "request_content_encoding_unsupported", "content_encoding", "Request body content encoding is unsupported. POST /v1/responses accepts identity or zstd; other JSON endpoints accept identity only."},
		{"images/generations", `{"model":"client-model","stream":true}`, "", 400, "image_streaming_unsupported", "stream", "Image API streaming is not supported yet."},
		{edit, "{}", "", 415, "image_edit_content_type_unsupported", "content_type", "Images edits require multipart/form-data with a valid boundary."},
		{edit, m + end, "", 400, "image_edit_image_required", "image", "Images edit request must contain at least one image."},
		{edit, image + m + m + end, "", 400, "image_edit_duplicate_model", "model", "Images edit request must contain exactly one model field."},
		{edit, image + m + end, "gzip", 415, "image_edit_content_encoding_unsupported", "content_encoding", "Images edits do not support encoded request bodies."},
		{edit, strings.Replace(image, "png\r\n", "pixels\r\n", 1) + m + end, "", 413, "image_edit_file_too_large", "image", "An Images edit file exceeds the configured size limit."},
		{edit, strings.Repeat(image, 17) + m + end, "", 400, "image_edit_too_many_images", "image", "Images edits support at most 16 input images."},
		{edit, image + m + "--m\r\nContent-Disposition: form-data; name=\"stream\"\r\n\r\ntrue\r\n" + end, "", 400, "image_streaming_unsupported", "stream", "Image API streaming is not supported yet."},
	} {
		t.Run(tt.code, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), "POST", base+tt.path, strings.NewReader(tt.body))
			check(t, err)
			req.Header.Set("Authorization", "Bearer local-parity-only")
			req.Header.Set("Content-Type", "application/json")
			if strings.HasPrefix(tt.body, "--m") {
				req.Header.Set("Content-Type", "multipart/form-data; boundary=m")
			}
			if tt.encoding != "" {
				req.Header.Set("Content-Encoding", tt.encoding)
			}
			res, err := http.DefaultClient.Do(req)
			check(t, err)
			defer res.Body.Close()
			var data struct{ Error map[string]any }
			check(t, json.NewDecoder(res.Body).Decode(&data))
			e := data.Error
			kind := "invalid_request_error"
			if tt.status >= 500 {
				kind = "api_error"
			}
			var param any
			if tt.param != "" {
				param = tt.param
			}
			if _, ok := e["param"]; !ok || res.StatusCode != tt.status || e["type"] != kind || e["param"] != param || e["message"] != tt.msg || e["code"] != tt.code {
				t.Fatalf("HTTP %d %v", res.StatusCode, e)
			}
		})
	}
}

func TestPublicAdmission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		code, kind string
	}{
		{"auth", 401, "invalid_api_key", "authentication_error"},
		{"forbidden", 403, "permission_denied", "permission_error"},
		{"quota", 429, "insufficient_quota", "insufficient_quota"},
		{"rpm", 429, "rate_limit_exceeded", "rate_limit_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := errorServer(t, func(_ *routing.Snapshot, k *routing.Key) {
				switch tc.name {
				case "forbidden":
					k.Permissions = nil
				case "rpm":
					k.RPM = 1
				case "quota":
					k.Quota = k.Used
				}
			})
			url := base + "responses"
			h := http.Header{}
			if tc.name != "auth" {
				h.Set("Authorization", "Bearer local-parity-only")
			}
			post := func() *http.Response {
				req, err := http.NewRequestWithContext(t.Context(), "POST", url, strings.NewReader(`{}`))
				check(t, err)
				req.Header = h.Clone()
				res, err := http.DefaultClient.Do(req)
				check(t, err)
				t.Cleanup(func() { res.Body.Close() })
				return res
			}
			if tc.name == "rpm" {
				post()
			}
			assert := func(res *http.Response) {
				var body map[string]any
				check(t, json.NewDecoder(res.Body).Decode(&body))
				e := body["error"].(map[string]any)
				if res.StatusCode != tc.status || e["code"] != tc.code || e["type"] != tc.kind || body["status"] != nil {
					t.Fatalf("HTTP %d %v", res.StatusCode, body)
				}
				if (res.Header.Get("WWW-Authenticate") == "Bearer") != (tc.status == 401) {
					t.Fatal(res.Header)
				}
				if seconds, _ := strconv.Atoi(res.Header.Get("Retry-After")); (seconds > 0 && seconds <= 60) != (tc.name == "rpm") {
					t.Fatal(res.Header)
				}
			}
			assert(post())
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: h})
			if tc.status != 429 {
				if err == nil || res == nil {
					t.Fatalf("unverified upgrade: %v", err)
				}
				defer res.Body.Close()
				assert(res)
				return
			}
			check(t, err)
			defer conn.CloseNow()
			check(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"client-model"}`)))
			_, raw, err := conn.Read(ctx)
			check(t, err)
			var event struct {
				Type    string
				Status  int
				Error   map[string]string
				Headers map[string]int
			}
			check(t, json.Unmarshal(raw, &event))
			if event.Type != "error" || event.Status != 429 || event.Error["code"] != tc.code || event.Error["type"] != tc.kind || event.Headers == nil || (event.Headers["retry-after"] > 0) != (tc.name == "rpm") {
				t.Fatal(string(raw))
			}
		})
	}
}

func TestPublicUpgradeUnavailable(t *testing.T) {
	base := errorServer(t, func(s *routing.Snapshot, k *routing.Key) { delete(s.Routes, [2]string{"responses-ws", "client-model"}) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"responses", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-parity-only"}}})
	if err == nil {
		conn.CloseNow()
		t.Fatal("accepted upgrade without an eligible WS candidate")
	}
	if res == nil || res.StatusCode != 426 {
		t.Fatalf("upgrade error: %v %v", res, err)
	}
	defer res.Body.Close()
	var data struct{ Error map[string]any }
	check(t, json.NewDecoder(res.Body).Decode(&data))
	if data.Error["code"] != "websocket_unavailable" || data.Error["type"] != "invalid_request_error" {
		t.Fatal(data.Error)
	}
}

func TestPublicResponseHeaderTimeout(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer mock.Close()
	_, endpoint := relayFixture(t, t.Context(), "", mock.URL, func(s *routing.Snapshot) {
		c := s.Routes[[2]string{"responses", "client-model"}].Candidates[0]
		c.Connector = "general"
		c.Head = 200 * time.Millisecond
	})
	req, err := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(`{"model":"client-model","input":"x"}`))
	check(t, err)
	req.Header.Set("Authorization", "Bearer local-parity-only")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	var data struct{ Error map[string]any }
	check(t, json.NewDecoder(res.Body).Decode(&data))
	if res.StatusCode != 504 || data.Error["code"] != "response_header_timeout" || data.Error["type"] != "api_error" {
		t.Fatal(res.StatusCode, data.Error)
	}
}
