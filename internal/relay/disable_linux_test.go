package relay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/probe"
)

func TestDisableReportClassification(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"invalid prompt: configured","code":"invalid_input"},"input":"configured"}`)
		case 2:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":"`+strings.Repeat("x", 5000)+`","type":"configured","message":"`+strings.Repeat("y", 17000)+`"}}`)
		case 3:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":"configured"}}`+strings.Repeat(" ", 64<<10))
		case 4:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":"","type":"configured","message":"`+strings.Repeat("y", 17000)+`"}}`)
		case 5:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"code":"model_not_found"}}`)
		case 6:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"code":"invalid_request_error","param":"model"}}`)
		case 7:
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"code":"busy"},"message":`)
		case 8:
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"code":"rate_limit_exceeded"}}`)
		default:
			t.Error("unexpected extra request")
		}
	}))
	defer mock.Close()
	s := fixtureService(t, ctx, mock.URL, "codex", `{"account_id":"mock-account"}`, false, nil)
	defer s.Close()
	_, err := s.DB.Exec(`UPDATE channel_capabilities SET auto_disable_allowed=TRUE,updated_at=ag_now();UPDATE system_settings SET value=json_patch(value,'{"automatic_disable":{"enabled":true,"error_status_codes":[404,429,503],"error_message_keywords":["configured"]}}'),updated_at=ag_now() WHERE setting_key='forwarding_policy'`)
	check(t, err)
	check(t, s.Runtime.Reload(ctx, s.DB, true))
	generalHTTP(s.Runtime.Current())
	c := s.Runtime.Current().Routes[[2]string{"responses", "client-model"}].Candidates[0]
	worker := probe.New(s.DB, true, s.Runtime, "", nil)
	s.ReportFailure = worker.Report
	h := s.Handler()
	send := func(status, queued int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, streamRequest(ctx))
		if n, _ := worker.QueueLoad(); w.Code != status || n != queued {
			t.Fatalf("HTTP %d queued %d, want %d/%d", w.Code, n, status, queued)
		}
	}
	send(400, 0)
	send(400, 0)
	send(400, 0)
	send(400, 1)
	send(404, 1)
	send(404, 1)
	send(503, 2)
	minimum := time.Now().Add(120 * time.Second)
	send(429, 2)
	d := s.Runtime.ChannelDecisions(c.Channel)
	if len(d) != 1 || d[0].Reason != "rate_limit" || d[0].RetryAt == nil || d[0].RetryAt.Before(minimum) {
		t.Fatalf("expected Retry-After resource cooldown: %+v", d)
	}
	check(t, s.Drain(ctx))
}
