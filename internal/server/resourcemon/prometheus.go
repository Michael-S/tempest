package resourcemon

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Prometheus formats a snapshot as Prometheus text exposition (version
// 0.0.4), one metric per line in a fixed order.
//
// Process metrics are omitted when /proc/self/status was unreadable, and the
// service cgroup metrics are omitted when the cgroup could not be read, so a
// scrape never reports a false zero for an unavailable section. Go and Tempest
// metrics are always emitted. service_cgroup_memory_max_bytes is 0 when
// memory.max is "max" (unlimited); its HELP line says so.
func Prometheus(s Snapshot) string {
	var b strings.Builder

	if s.Process.Available {
		gauge(&b, "tempest_process_rss_bytes", "Resident set size in bytes.", s.Process.RSSBytes)
		gauge(&b, "tempest_process_hwm_bytes", "Peak resident set size in bytes.", s.Process.HWMBytes)
		if s.Process.SmapsAvailable {
			gauge(&b, "tempest_process_pss_bytes", "Proportional set size in bytes.", s.Process.PssBytes)
			gauge(&b, "tempest_process_private_bytes", "Private clean plus private dirty memory in bytes.", s.Process.PrivateBytes)
		}
		gauge(&b, "tempest_process_threads", "Number of OS threads.", s.Process.Threads)
	}

	gauge(&b, "tempest_go_heap_alloc_bytes", "Bytes of allocated Go heap objects.", s.GoRuntime.HeapAlloc)
	gauge(&b, "tempest_go_heap_inuse_bytes", "Bytes in span classes that are in use.", s.GoRuntime.HeapInuse)
	gauge(&b, "tempest_go_heap_idle_bytes", "Bytes in spans owned by the heap but not in use.", s.GoRuntime.HeapIdle)
	gauge(&b, "tempest_go_heap_released_bytes", "Bytes of idle spans returned to the OS.", s.GoRuntime.HeapReleased)
	gauge(&b, "tempest_go_sys_bytes", "Total bytes obtained from the OS by the Go runtime.", s.GoRuntime.Sys)
	gauge(&b, "tempest_go_next_gc_bytes", "Heap size target for the next garbage collection.", s.GoRuntime.NextGC)
	gauge(&b, "tempest_go_goroutines", "Number of goroutines.", s.GoRuntime.Goroutines)
	gauge(&b, "tempest_go_gc_cycles_total", "Number of completed GC cycles.", s.GoRuntime.NumGC)

	if s.ServiceCgroup.Available {
		gauge(&b, "tempest_service_cgroup_memory_current_bytes", "Memory currently charged to the service's cgroup, in bytes.", s.ServiceCgroup.MemoryCurrentBytes)
		gauge(&b, "tempest_service_cgroup_memory_max_bytes", "Memory limit of the service's cgroup in bytes (0 means unlimited).", s.ServiceCgroup.MemoryMaxBytes)
	}

	gauge(&b, "tempest_containers_running", "Number of running grain containers.", s.Tempest.ContainersRunning)
	gauge(&b, "tempest_grain_sessions_cached", "Number of cached grain web sessions.", s.Tempest.GrainSessionsCached)
	gauge(&b, "tempest_debug_rings", "Number of retained per-grain debug log rings.", s.Tempest.DebugRings)
	gauge(&b, "tempest_debug_ring_bytes", "Bytes of retained debug log text across all rings.", s.Tempest.DebugRingBytes)

	emitInterfaceMetrics(&b, s.Interfaces)

	emitDatabaseMetrics(&b, s.Database)

	return b.String()
}

// emitDatabaseMetrics writes the M18-05 database pool/transaction/busy/WAL
// metrics in one block after the interface metrics. The block is omitted when
// the snapshot has no database section (Available=false), matching the other
// sections: a scrape never reports a false zero. Values are plain decimals.
func emitDatabaseMetrics(b *strings.Builder, s DBStats) {
	if !s.Available {
		return
	}
	gauge(b, "tempest_db_pool_open_connections", "Open database connections across the reader pool and writer handle.", s.PoolOpenConnections)
	gauge(b, "tempest_db_pool_idle_connections", "Idle database connections across the reader pool and writer handle.", s.PoolIdleConnections)
	gauge(b, "tempest_db_pool_in_use_connections", "Database connections currently in use.", s.PoolInUseConnections)
	gauge(b, "tempest_db_pool_wait_count_total", "Number of times a database connection waited for the pool.", s.PoolWaitCount)
	counter(b, "tempest_db_pool_wait_seconds_total", "Cumulative time spent waiting for a database connection, in seconds.", formatFloat(s.PoolWaitDurationSeconds))
	counter(b, "tempest_db_busy_errors_total", "SQLite lock-contention (busy/locked) errors observed.", s.BusyErrors)
	counter(b, "tempest_db_write_tx_total", "Committed write transactions.", s.WriteTxCommitted)
	counter(b, "tempest_db_write_tx_rollbacks_total", "Rolled-back write transactions.", s.WriteTxRolledBack)
	counter(b, "tempest_db_write_tx_duration_seconds_sum", "Cumulative duration of completed write transactions, in seconds.", formatFloat(s.WriteTxDurationSecondsSum))
	gauge(b, "tempest_db_write_tx_duration_seconds_max", "Longest completed write transaction, in seconds.", formatFloat(s.WriteTxDurationSecondsMax))
	counter(b, "tempest_db_read_tx_total", "Completed read transactions.", s.ReadTxCount)
	counter(b, "tempest_db_read_tx_duration_seconds_sum", "Cumulative duration of completed read transactions, in seconds.", formatFloat(s.ReadTxDurationSecondsSum))
	gauge(b, "tempest_db_wal_bytes", "Size of the database WAL file in bytes (0 when unavailable or in-memory).", s.WALBytes)
}

// counter writes a Prometheus counter metric: HELP, TYPE and one sample line
// with a preformatted plain-decimal value.
func counter(b *strings.Builder, name, help string, value any) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s counter\n", name)
	fmt.Fprintf(b, "%s %v\n", name, value)
}

// formatFloat renders seconds as a plain decimal number (no exponent) so the
// Prometheus exposition values stay ordinary decimals even for microsecond
// durations.
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// emitInterfaceMetrics writes the M9-06 interface-serving metrics. Label
// values are escaped; per-grain lines are sorted by grain id so output is
// deterministic.
func emitInterfaceMetrics(b *strings.Builder, st InterfaceStats) {
	metricHeader(b, "tempest_interface_requests_total",
		"HTTP requests observed per client interface category.", "counter")
	for _, c := range st.Categories {
		labeledMetric(b, "tempest_interface_requests_total", "interface", c.Interface, c.Requests)
	}
	metricHeader(b, "tempest_interface_active_requests",
		"Requests currently being served per client interface category.", "gauge")
	for _, c := range st.Categories {
		labeledMetric(b, "tempest_interface_active_requests", "interface", c.Interface, c.Active)
	}
	metricHeader(b, "tempest_interface_request_bytes_total",
		"Request body bytes read per client interface category.", "counter")
	for _, c := range st.Categories {
		labeledMetric(b, "tempest_interface_request_bytes_total", "interface", c.Interface, c.RequestBytes)
	}
	metricHeader(b, "tempest_interface_response_bytes_total",
		"Response body bytes written per client interface category.", "counter")
	for _, c := range st.Categories {
		labeledMetric(b, "tempest_interface_response_bytes_total", "interface", c.Interface, c.ResponseBytes)
	}

	gauge(b, "tempest_interface_capnp_connections_open",
		"Open browser capnp API websocket connections.", st.Capnp.ConnectionsOpen)
	metricHeader(b, "tempest_interface_capnp_messages_total",
		"Capnp messages exchanged over browser websockets.", "counter")
	labeledMetric(b, "tempest_interface_capnp_messages_total", "direction", "in", st.Capnp.InMessages)
	labeledMetric(b, "tempest_interface_capnp_messages_total", "direction", "out", st.Capnp.OutMessages)
	metricHeader(b, "tempest_interface_capnp_bytes_total",
		"Capnp payload bytes exchanged over browser websockets.", "counter")
	labeledMetric(b, "tempest_interface_capnp_bytes_total", "direction", "in", st.Capnp.InBytes)
	labeledMetric(b, "tempest_interface_capnp_bytes_total", "direction", "out", st.Capnp.OutBytes)

	grains := append([]InterfaceGrainStats(nil), st.Grains...)
	sort.SliceStable(grains, func(i, j int) bool { return grains[i].GrainID < grains[j].GrainID })
	metricHeader(b, "tempest_interface_grain_proxy_requests_total",
		"Reverse-proxied app UI requests per tracked grain.", "counter")
	for _, g := range grains {
		labeledMetric(b, "tempest_interface_grain_proxy_requests_total", "grain", g.GrainID, g.Requests)
	}
	metricHeader(b, "tempest_interface_grain_proxy_active_requests",
		"Reverse-proxied app UI requests currently being served per tracked grain.", "gauge")
	for _, g := range grains {
		labeledMetric(b, "tempest_interface_grain_proxy_active_requests", "grain", g.GrainID, g.Active)
	}
	metricHeader(b, "tempest_interface_grain_proxy_response_bytes_total",
		"Reverse-proxied app UI response bytes per tracked grain.", "counter")
	for _, g := range grains {
		labeledMetric(b, "tempest_interface_grain_proxy_response_bytes_total", "grain", g.GrainID, g.ResponseBytes)
	}
}

func metricHeader(b *strings.Builder, name, help, typ string) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s %s\n", name, typ)
}

var prometheusLabelEscaper = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	"\n", `\n`,
)

func labeledMetric(b *strings.Builder, name, labelName, labelValue string, value any) {
	fmt.Fprintf(b, "%s{%s=\"%s\"} %v\n", name, labelName,
		prometheusLabelEscaper.Replace(labelValue), value)
}

func gauge(b *strings.Builder, name, help string, value any) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s gauge\n", name)
	fmt.Fprintf(b, "%s %v\n", name, value)
}
