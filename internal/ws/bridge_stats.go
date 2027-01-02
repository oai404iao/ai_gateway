package ws

import "maps"

type BridgeStats struct {
	Idle                    int               `json:"idle"`
	InFlight                int               `json:"in_flight"`
	ShadowEntries           int               `json:"shadow_entries"`
	EligibleTotal           uint64            `json:"eligible_total"`
	ObserveTotal            uint64            `json:"observe_total"`
	WouldDeltaTotal         uint64            `json:"would_delta_total"`
	HTTPFullTotal           uint64            `json:"http_full_total"`
	WSFullTotal             uint64            `json:"ws_full_total"`
	WSDeltaTotal            uint64            `json:"ws_delta_total"`
	WSUpgradeTotal          uint64            `json:"ws_upgrade_total"`
	WSPrewriteFallbackTotal uint64            `json:"ws_prewrite_fallback_total"`
	WSLostTotal             uint64            `json:"ws_lost_total"`
	ReasonsTotal            map[string]uint64 `json:"reasons_total"`
}

func (h *Handler) BridgeStats() BridgeStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := &h.bridges
	out := p.stats
	out.ReasonsTotal = maps.Clone(p.stats.ReasonsTotal)
	if out.ReasonsTotal == nil {
		out.ReasonsTotal = map[string]uint64{}
	}
	out.Idle = len(p.idle)
	out.ShadowEntries = len(p.shadow)
	return out
}
func (h *Handler) RecordBridgeSkip(s string) {
	h.mu.Lock()
	h.bridges.stats.reason(s)
	h.mu.Unlock()
}
func (stats *BridgeStats) reason(s string) {
	if stats.ReasonsTotal == nil {
		stats.ReasonsTotal = make(map[string]uint64)
	}
	stats.ReasonsTotal[s]++
}

func (b *BridgeTurn) HTTPStart() {
	if b == nil || b.done || b.started {
		return
	}
	b.started = true
	h := b.h
	h.mu.Lock()
	h.bridges.stats.HTTPFullTotal++
	h.bridges.stats.reason(b.Reason)
	h.mu.Unlock()
}
