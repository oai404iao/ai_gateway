package settings

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

var started = time.Now().UTC()
var cpu struct {
	sync.Mutex
	total, idle, process int64
}

func readCPU() (any, any) {
	host, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil, nil
	}
	proc, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return nil, nil
	}
	fields := strings.Fields(strings.SplitN(string(host), "\n", 2)[0])
	p := strings.Fields(string(proc)[strings.LastIndex(string(proc), ")")+1:])
	if len(fields) < 9 || len(p) < 13 {
		return nil, nil
	}
	var total, idle int64
	for i, s := range fields[1:9] {
		v, e := strconv.ParseInt(s, 10, 64)
		if e != nil {
			return nil, nil
		}
		total += v
		if i == 3 || i == 4 {
			idle += v
		}
	}
	user, e := strconv.ParseInt(p[11], 10, 64)
	kernel, f := strconv.ParseInt(p[12], 10, 64)
	if e != nil || f != nil {
		return nil, nil
	}
	process := user + kernel
	cpu.Lock()
	defer cpu.Unlock()
	prev := cpu.total
	elapsed := total - prev
	if elapsed <= 0 {
		return nil, nil
	}
	busy := elapsed - (idle - cpu.idle)
	used := process - cpu.process
	cpu.total, cpu.idle, cpu.process = total, idle, process
	if prev == 0 {
		return nil, nil
	}
	return percent(busy, elapsed), percent(used, elapsed)
}

func percent(part, total int64) any {
	if total <= 0 {
		return nil
	}
	return min(100.0, max(0.0, 100*float64(part)/float64(total)))
}

func fields(path string) map[string]int64 {
	raw, _ := os.ReadFile(path)
	values := map[string]int64{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		var n int64
		if _, err := fmt.Sscan(v, &n); err == nil {
			values[k] = n
		}
	}
	return values
}

func missing(keys string) object {
	result := object{}
	for k := range strings.FieldsSeq(keys) {
		result[k] = nil
	}
	return result
}

func queue(depth, capacity int) object {
	return object{"depth": depth, "capacity": capacity, "utilization_percent": percent(int64(depth), int64(capacity))}
}

func (s *service) load(ctx context.Context) object {
	now := time.Now().UTC()
	host := missing("cpu_usage_percent load_average_1m load_average_5m load_average_15m memory_total_bytes memory_used_bytes memory_usage_percent")
	host["logical_cpu_count"] = runtime.NumCPU()
	process := missing("cpu_usage_percent resident_memory_bytes resident_memory_percent open_file_descriptors threads")
	host["cpu_usage_percent"], process["cpu_usage_percent"] = readCPU()
	if b, e := os.ReadFile("/proc/loadavg"); e == nil {
		var a, c, d float64
		if _, e = fmt.Sscan(string(b), &a, &c, &d); e == nil {
			host["load_average_1m"], host["load_average_5m"], host["load_average_15m"] = a, c, d
		}
	}
	mem := fields("/proc/meminfo")
	total := mem["MemTotal"]
	if free, ok := mem["MemAvailable"]; ok && total > 0 {
		host["memory_total_bytes"] = total * 1024
		host["memory_used_bytes"] = (total - free) * 1024
		host["memory_usage_percent"] = percent(total-free, total)
	}
	proc := fields("/proc/self/status")
	if n, ok := proc["Threads"]; ok {
		process["threads"] = n
	}
	if rss, ok := proc["VmRSS"]; ok {
		process["resident_memory_bytes"] = rss * 1024
		process["resident_memory_percent"] = percent(rss, total)
	}
	if files, err := os.ReadDir("/proc/self/fd"); err == nil {
		process["open_file_descriptors"] = len(files)
	}
	runtimeLoad := missing(`tracked_api_keys requests_in_current_windows in_flight_requests routing_in_flight_requests
		tracked_channels cooling_down_channels half_open_channels session_affinity_entries
		max_in_flight_requests in_flight_image_requests max_image_requests decoded_input_bytes max_decoded_input_bytes
		rejected_in_flight_total rejected_images_total rejected_input_total skipped_probe_rounds_total
		upload_idle_timeout_seconds upload_timeouts_total draining_requests drain_stops_total`)
	httpPool := missing("active_resources retired_resources_total go_transports go_idle_connections go_leases rust_idle_connections rust_leases")
	ws := missing(`active_downstream_sessions max_downstream_sessions rejected_downstream_sessions_total
		downstream_idle_timeout_seconds downstream_idle_timeouts_total idle_upstream_connections leased_upstream_connections
		pool_capacity idle_pool_utilization_percent pool_hits_total pool_misses_total pool_discarded_total idle_timeout_seconds max_connection_age_seconds`)
	queues := object{}
	queues["automatic_disable"] = missing("depth capacity utilization_percent")
	accounting := object{"active_intents": nil, "reconciliation_required": nil, "pending_financial_retries": 0, "settled_total": 0, "settlement_failures_total": 0, "accounting_available": false}
	logs := object{"queue_depth": 0, "queue_capacity": requestlog.Capacity, "written_total": 0, "dropped_total": 0, "write_failures_total": 0}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var image, continuation any
	var publication routing.Publication
	if s.relay != nil {
		if s.relay.ImageDir != "" {
			image = s.relay.ImageSpool.Stats(s.relay.ImageDir)
		}
		publication = s.relay.Runtime.Status()
		l := s.relay.Load()
		continuation = l.Continuation
		runtimeLoad["tracked_api_keys"] = l.Routing.TrackedKeys
		runtimeLoad["requests_in_current_windows"] = l.Routing.Requests
		runtimeLoad["in_flight_requests"] = l.Routing.InFlight
		runtimeLoad["max_in_flight_requests"] = l.Routing.MaxInFlight
		runtimeLoad["in_flight_image_requests"] = l.Routing.Images
		runtimeLoad["max_image_requests"] = l.Routing.MaxImages
		runtimeLoad["decoded_input_bytes"] = l.Routing.InputBytes
		runtimeLoad["max_decoded_input_bytes"] = l.Routing.MaxInputBytes
		runtimeLoad["rejected_in_flight_total"] = l.Routing.RejectedFull
		runtimeLoad["rejected_images_total"] = l.Routing.RejectedImages
		runtimeLoad["rejected_input_total"] = l.Routing.RejectedInput
		runtimeLoad["skipped_probe_rounds_total"] = l.Routing.SkippedProbeRounds
		runtimeLoad["upload_idle_timeout_seconds"] = int64(s.relay.UploadIdleTimeout / time.Second)
		runtimeLoad["upload_timeouts_total"] = l.UploadTimeouts
		runtimeLoad["draining_requests"] = l.Draining
		if l.DrainStops == nil {
			l.DrainStops = map[string]uint64{}
		}
		runtimeLoad["drain_stops_total"] = l.DrainStops
		runtimeLoad["routing_in_flight_requests"] = l.Routed
		runtimeLoad["tracked_channels"] = l.Routing.TrackedChannels
		runtimeLoad["cooling_down_channels"] = l.Routing.Cooling
		runtimeLoad["half_open_channels"] = l.Routing.HalfOpen
		runtimeLoad["session_affinity_entries"] = l.Affinity
		httpPool["active_resources"] = l.HTTPPool.Active
		httpPool["retired_resources_total"] = l.HTTPPool.Retired
		httpPool["go_transports"] = l.HTTPPool.GoTransports
		httpPool["go_idle_connections"] = l.HTTPPool.GoIdle
		httpPool["go_leases"] = l.HTTPPool.GoLeased
		w := l.WebSocket
		ws["active_downstream_sessions"] = w.Sessions
		ws["max_downstream_sessions"] = w.MaxSessions
		ws["rejected_downstream_sessions_total"] = w.RejectedSessions
		ws["downstream_idle_timeout_seconds"] = int64(w.DownstreamIdle / time.Second)
		ws["downstream_idle_timeouts_total"] = w.DownstreamIdleTimeouts
		ws["idle_upstream_connections"] = w.Idle
		ws["leased_upstream_connections"] = w.Leased
		ws["pool_capacity"] = w.Capacity
		ws["idle_pool_utilization_percent"] = percent(int64(w.Idle), int64(w.Capacity))
		ws["pool_hits_total"] = w.Hits
		ws["pool_misses_total"] = w.Misses
		ws["pool_discarded_total"] = w.Discarded
		ws["idle_timeout_seconds"] = int64(w.IdleTimeout / time.Second)
		ws["max_connection_age_seconds"] = int64(w.MaxAge / time.Second)
		if s.relay.DisableQueue != nil {
			queues["automatic_disable"] = queue(s.relay.DisableQueue())
		}
		stats := s.relay.Logs.Stats()
		logs["queue_depth"], logs["written_total"], logs["dropped_total"], logs["write_failures_total"] = stats.Depth, stats.Written, stats.Dropped, stats.Failures
		accounting["pending_financial_retries"], accounting["settled_total"], accounting["settlement_failures_total"], accounting["accounting_available"] = l.Ledger.Pending, l.Ledger.Settled, l.Ledger.SettlementFailures, l.Ledger.Available
	} else if v, _, err := read(s.db.QueryRowContext(ctx, getSettings)); err == nil {
		cfg := v["websocket"].(object)
		ws["pool_capacity"], ws["idle_timeout_seconds"], ws["max_connection_age_seconds"] = cfg["max_idle_connections"], cfg["idle_timeout_seconds"], cfg["max_connection_age_seconds"]
	}
	var active, reconcile int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE failure_code IS NULL),count(*) FILTER(WHERE failure_code IS NOT NULL) FROM request_intents`).Scan(&active, &reconcile); err == nil {
		accounting["active_intents"], accounting["reconciliation_required"] = active, reconcile
	} else {
		accounting["accounting_available"] = false
	}
	db := s.db.Stats()
	pool := object{"size": db.OpenConnections, "idle": db.Idle, "in_use": db.InUse, "capacity": db.MaxOpenConnections, "utilization_percent": percent(int64(db.InUse), int64(db.MaxOpenConnections))}
	out := object{"configuration": publication, "image_body_spool": image, "started_at": started, "sampled_at": now, "uptime_seconds": int(now.Sub(started).Seconds()), "host": host, "process": process, "runtime": runtimeLoad, "http_pool": httpPool, "websocket": ws, "queues": queues, "accounting": accounting, "request_log": logs, "database": object{"control_plane": pool, "request_log": pool}}
	if s.relay != nil {
		out["responses_continuation"] = continuation
	}
	return out
}
