package resourcemon

import (
	"fmt"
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

	return b.String()
}

func gauge(b *strings.Builder, name, help string, value any) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s gauge\n", name)
	fmt.Fprintf(b, "%s %v\n", name, value)
}
