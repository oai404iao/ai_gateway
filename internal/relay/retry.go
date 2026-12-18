package relay

import (
	"encoding/json"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/routing"
)

type retryPlan struct {
	service *Service
	q       *request
	cfg     *routing.Settings
	tried   map[*routing.Candidate]bool
	retries int
}

// A connector that could not prepare an attempt has not used a dispatch slot.
func (p *retryPlan) next(prepareFailed bool) bool {
	q := p.q
	c := q.candidate
	if q.session != nil && q.session.hit != nil && q.session.hit.candidate == c.Identity() && c.Connector == "codex" {
		return false
	}
	if !prepareFailed {
		if !p.cfg.Retry.Enabled || p.retries >= p.cfg.Retry.Max {
			return false
		}
		// Images and the Codex HTTP adapter do not permit automatic replay.
		if strings.HasPrefix(q.ev.Operation, "images_") || c.Connector == "codex" && q.ev.Operation != "responses-ws" {
			return false
		}
	}
	if p.tried == nil {
		if q.ev.Operation == "responses" {
			var input struct {
				Previous json.RawMessage `json:"previous_response_id"`
			}
			if json.Unmarshal(q.in.Body, &input) != nil || len(input.Previous) != 0 && string(input.Previous) != "null" {
				return false
			}
		}
		p.tried = make(map[*routing.Candidate]bool)
	}
	p.tried[c.Candidate] = true
	next := p.service.State.Pick(q.route, q.key, p.tried, routing.Preference{Stream: q.in.Stream})
	if next == nil {
		return false
	}
	if !prepareFailed {
		p.retries++
	}
	p.service.ProxyLog.Info("proxy_request_retry", "id", q.ev.ID, "operation", q.ev.Operation, "attempt", p.retries+1, "prepare_failed", prepareFailed)
	c.Release()
	p.service.bindings.forget(q.session)
	q.candidate = next
	q.out = nil
	return true
}
