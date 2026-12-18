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
	runtimeLoad := missing("tracked_api_keys requests_in_current_windows in_flight_requests routing_in_flight_requests tracked_channels cooling_down_channels half_open_channels session_affinity_entries")
	ws := missing("active_downstream_sessions idle_upstream_connections leased_upstream_connections pool_capacity idle_pool_utilization_percent pool_hits_total pool_misses_total pool_discarded_total idle_timeout_seconds max_connection_age_seconds")
	queues := object{}
	for _, name := range []string{"request_log_notifications", "request_log_projection", "automatic_disable"} {
		queues[name] = missing("depth capacity utilization_percent")
	}
	logs := missing("spool_pending_bytes ingress_backlog_rows_estimate ingress_oldest_age_seconds settlement_backlog_rows settlement_oldest_age_seconds recorded_total spooled_total projected_rows_total projection_deferred_total settled_rows_total spool_append_failures_total ingress_failures_total projection_failures_total settlement_failures_total")
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var image any
	if s.relay != nil {
		if s.relay.ImageDir != "" {
			image = s.relay.ImageSpool.Stats(s.relay.ImageDir)
		}
		l := s.relay.Load()
		runtimeLoad["tracked_api_keys"] = l.Routing.TrackedKeys
		runtimeLoad["requests_in_current_windows"] = l.Routing.Requests
		runtimeLoad["in_flight_requests"] = l.Routing.InFlight
		runtimeLoad["routing_in_flight_requests"] = l.Routed
		runtimeLoad["tracked_channels"] = l.Routing.TrackedChannels
		runtimeLoad["cooling_down_channels"] = l.Routing.Cooling
		runtimeLoad["half_open_channels"] = l.Routing.HalfOpen
		runtimeLoad["session_affinity_entries"] = l.Affinity
		w := l.WebSocket
		ws["active_downstream_sessions"] = w.Sessions
		ws["idle_upstream_connections"] = w.Idle
		ws["leased_upstream_connections"] = w.Leased
		ws["pool_capacity"] = w.Capacity
		ws["idle_pool_utilization_percent"] = percent(int64(w.Idle), int64(w.Capacity))
		ws["pool_hits_total"] = w.Hits
		ws["pool_misses_total"] = w.Misses
		ws["pool_discarded_total"] = w.Discarded
		ws["idle_timeout_seconds"] = int64(w.IdleTimeout / time.Second)
		ws["max_connection_age_seconds"] = int64(w.MaxAge / time.Second)
		queues["request_log_notifications"] = queue(l.WakeDepth, l.WakeCapacity)
		if s.relay.DisableQueue != nil {
			queues["automatic_disable"] = queue(s.relay.DisableQueue())
		}
		logs["spool_pending_bytes"] = l.Journal.PendingBytes
		logs["recorded_total"] = l.Journal.Recorded
		logs["spooled_total"] = l.Journal.Spooled
		logs["spool_append_failures_total"] = l.Journal.AppendFailures
		logs["projected_rows_total"] = l.Ledger.Projected
		logs["settled_rows_total"] = l.Ledger.Settled
		logs["ingress_failures_total"] = l.Ledger.IngressFailures
		logs["projection_failures_total"] = l.Ledger.ProjectionFailures
		logs["projection_deferred_total"] = l.Ledger.Deferred
		logs["settlement_failures_total"] = l.Ledger.SettlementFailures
	} else if v, _, err := read(s.db.QueryRowContext(ctx, getSettings)); err == nil {
		cfg := v["websocket"].(object)
		ws["pool_capacity"], ws["idle_timeout_seconds"], ws["max_connection_age_seconds"] = cfg["max_idle_connections"], cfg["idle_timeout_seconds"], cfg["max_connection_age_seconds"]
	}
	for name, sql := range map[string]string{"ingress": `SELECT count(*),min(staged_at) FROM request_log_ingest`, "settlement": `SELECT count(*),min(completed_at) FROM request_settlement_pending`} {
		var count int64
		var oldest any
		if err := s.db.QueryRowContext(ctx, sql).Scan(&count, &oldest); err != nil {
			continue
		}
		if name == "ingress" {
			logs["ingress_backlog_rows_estimate"] = count
		} else {
			logs["settlement_backlog_rows"] = count
		}
		if oldest != nil {
			t, ok := oldest.(time.Time)
			if !ok {
				t, _ = time.Parse(time.RFC3339Nano, fmt.Sprint(oldest))
			}
			if !t.IsZero() {
				logs[name+"_oldest_age_seconds"] = max(0, int(now.Sub(t).Seconds()))
			}
		}
	}
	db := s.db.Stats()
	pool := object{"size": db.OpenConnections, "idle": db.Idle, "in_use": db.InUse, "capacity": db.MaxOpenConnections, "utilization_percent": percent(int64(db.InUse), int64(db.MaxOpenConnections))}
	return object{"image_body_spool": image, "started_at": started, "sampled_at": now, "uptime_seconds": int(now.Sub(started).Seconds()), "host": host, "process": process, "runtime": runtimeLoad, "websocket": ws, "queues": queues, "request_log": logs, "database": object{"control_plane": pool, "request_log": pool}}
}
