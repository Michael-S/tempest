package resourcemon

import (
	"runtime"
	"runtime/metrics"
)

// GoStats is the Go runtime's memory, garbage collector and goroutine state.
type GoStats struct {
	// runtime.ReadMemStats fields.
	HeapAlloc    uint64 `json:"heapAlloc"`
	HeapInuse    uint64 `json:"heapInuse"`
	HeapIdle     uint64 `json:"heapIdle"`
	HeapReleased uint64 `json:"heapReleased"`
	StackInuse   uint64 `json:"stackInuse"`
	Sys          uint64 `json:"sys"`
	NextGC       uint64 `json:"nextGc"`
	NumGC        uint32 `json:"numGc"`

	// Selected runtime/metrics values (runtime/metrics names in comments).
	HeapObjectsBytes         uint64 `json:"heapObjectsBytes"`         // /memory/classes/heap/objects:bytes
	HeapUnusedBytes          uint64 `json:"heapUnusedBytes"`          // /memory/classes/heap/unused:bytes
	HeapClassesReleasedBytes uint64 `json:"heapClassesReleasedBytes"` // /memory/classes/heap/released:bytes
	HeapStacksBytes          uint64 `json:"heapStacksBytes"`          // /memory/classes/heap/stacks:bytes
	MemoryTotalBytes         uint64 `json:"memoryTotalBytes"`         // /memory/classes/total:bytes
	GcHeapAllocsBytes        uint64 `json:"gcHeapAllocsBytes"`        // /gc/heap/allocs:bytes
	GcHeapGoalBytes          uint64 `json:"gcHeapGoalBytes"`          // /gc/heap/goal:bytes

	// Goroutines is runtime.NumGoroutine().
	Goroutines int `json:"goroutines"`
}

// ReadGo reads GoStats from the runtime. It never fails.
func ReadGo() GoStats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	st := GoStats{
		HeapAlloc:    m.HeapAlloc,
		HeapInuse:    m.HeapInuse,
		HeapIdle:     m.HeapIdle,
		HeapReleased: m.HeapReleased,
		StackInuse:   m.StackInuse,
		Sys:          m.Sys,
		NextGC:       m.NextGC,
		NumGC:        m.NumGC,
		Goroutines:   runtime.NumGoroutine(),
	}

	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
		{Name: "/memory/classes/heap/stacks:bytes"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/gc/heap/allocs:bytes"},
		{Name: "/gc/heap/goal:bytes"},
		{Name: "/sched/goroutines:goroutines"},
	}
	metrics.Read(samples)
	value := func(i int) uint64 {
		if samples[i].Value.Kind() == metrics.KindUint64 {
			return samples[i].Value.Uint64()
		}
		return 0
	}
	st.HeapObjectsBytes = value(0)
	st.HeapUnusedBytes = value(1)
	st.HeapClassesReleasedBytes = value(2)
	st.HeapStacksBytes = value(3)
	st.MemoryTotalBytes = value(4)
	st.GcHeapAllocsBytes = value(5)
	st.GcHeapGoalBytes = value(6)
	if n := value(7); n > 0 {
		st.Goroutines = int(n)
	}
	return st
}
