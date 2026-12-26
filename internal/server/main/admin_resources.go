package servermain

import (
	"fmt"
	"net/http"
	"sort"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/resourcemon"
	"zenhack.net/go/tempest/internal/server/settings"
)

// handleAdminResources implements GET /admin/resources (M9-04): a read-only
// admin overview of the server's own memory snapshot from M9-01 and the grain
// memory history captured by M9-03's sampler, grouped by app. It writes no
// audit rows and holds no database transaction while reading the snapshot or
// locking the sampler.
func (s *server) handleAdminResources(w http.ResponseWriter, req *http.Request) {
	_, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}

	// Read the live standby settings before opening the transaction: the
	// layered settings source queries the database itself.
	standbyEnabled, standbyTimeout := s.standbyServerDefaults()

	snap := s.Snapshot()

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin resources: beginning transaction", "error", err)
		http.Error(w, "could not load the resource overview", http.StatusInternalServerError)
		return
	}
	rows, ownerNames, err := loadGrainRowsWithOwners(tx)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin resources: loading grains with owners", "error", err)
		http.Error(w, "could not load the resource overview", http.StatusInternalServerError)
		return
	}
	tx.Rollback()

	// Read the sampler and copy the running-grain set after the transaction
	// is closed, so no database connection is held while those locks are
	// taken.
	var overview map[types.GrainID][]GrainSample
	if s.resources != nil {
		overview = s.resources.overview()
	}
	running := make(map[types.GrainID]bool)
	s.state.With(func(st *serverState) {
		for id := range st.containers.containersByGrainID {
			running[id] = true
		}
	})

	data := adminResourcesData{
		Server: adminResourcesServerSummary{
			ProcessAvailable: snap.Process.Available,
			SmapsAvailable:   snap.Process.SmapsAvailable,
			RSS:              formatByteCount(byteCount(snap.Process.RSSBytes)),
			PSS:              formatByteCount(byteCount(snap.Process.PssBytes)),
			HWM:              formatByteCount(byteCount(snap.Process.HWMBytes)),
			HeapAlloc:        formatByteCount(snap.GoRuntime.HeapAlloc),
			HeapInuse:        formatByteCount(snap.GoRuntime.HeapInuse),
			HeapSys:          formatByteCount(snap.GoRuntime.Sys),
			Goroutines:       snap.GoRuntime.Goroutines,
			GCCycles:         snap.GoRuntime.NumGC,
			CgroupAvailable:  snap.ServiceCgroup.Available,
			CgroupCurrent:    formatByteCount(byteCount(snap.ServiceCgroup.MemoryCurrentBytes)),
			CgroupUnlimited:  snap.ServiceCgroup.MemoryUnlimited,
			CgroupMax:        formatByteCount(byteCount(snap.ServiceCgroup.MemoryMaxBytes)),
			Containers:       snap.Tempest.ContainersRunning,
			GrainSessions:    snap.Tempest.GrainSessionsCached,
			DebugRings:       snap.Tempest.DebugRings,
			DebugRingBytes:   formatByteCount(byteCount(snap.Tempest.DebugRingBytes)),
		},
	}

	type appGroup struct {
		row adminResourceAppRow
	}
	groups := make(map[string]*appGroup)

	var totalCurrent, totalPeak uint64
	for _, row := range rows {
		hist := overview[row.ID]
		isRunning := running[row.ID]
		sleeping, _ := s.grainRuntimeState(row.ID)
		if len(hist) == 0 && !isRunning && !sleeping {
			continue
		}

		gr := adminResourceGrainRow{
			ID:          string(row.ID),
			Title:       row.Title,
			Owner:       string(row.Owner),
			OwnerName:   ownerNames[row.Owner],
			AppID:       row.AppID,
			PackageID:   row.PackageID,
			AppLabel:    row.AppID,
			Running:     isRunning,
			Sleeping:    sleeping,
			SampleCount: len(hist),
		}
		if gr.AppLabel == "" {
			gr.AppLabel = row.PackageID
		}

		var peak uint64
		if len(hist) == 0 {
			// Running but not sampled yet (the first sampler tick has not
			// happened): show pending zeros rather than reading cgroup files
			// in the request path.
			gr.Pending = true
		} else {
			summary := summarizeGrainHistory(hist)
			gr.Final = summary.Final
			gr.currentBytes = summary.CurrentBytes
			gr.LimitUnlimited = summary.LimitUnlimited
			gr.Limit = summary.Limit
			gr.Anon = summary.Anon
			gr.File = summary.File
			gr.EventsMax = summary.EventsMax
			gr.EventsOOMKill = summary.EventsOOMKill
			gr.LastSample = summary.LastSample
			peak = summary.PeakBytes
		}
		gr.Current = formatByteCount(gr.currentBytes)
		gr.Peak = formatByteCount(peak)
		if gr.Limit == "" {
			// No sample yet: there is no live cgroup limit to report.
			gr.LimitUnlimited = true
		}
		data.Grains = append(data.Grains, gr)
		totalCurrent += gr.currentBytes
		totalPeak += peak

		key := gr.AppLabel
		group := groups[key]
		if group == nil {
			group = &appGroup{row: adminResourceAppRow{App: key}}
			groups[key] = group
		}
		group.row.Grains++
		group.row.currentBytes += gr.currentBytes
		group.row.peakBytes += peak
	}

	// Sorted by current memory descending, then title and id, so the page
	// and its tests are deterministic.
	sort.SliceStable(data.Grains, func(i, j int) bool {
		a, b := data.Grains[i], data.Grains[j]
		if a.currentBytes != b.currentBytes {
			return a.currentBytes > b.currentBytes
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.ID < b.ID
	})

	for _, group := range groups {
		group.row.Current = formatByteCount(group.row.currentBytes)
		group.row.Peak = formatByteCount(group.row.peakBytes)
		data.ByApp = append(data.ByApp, group.row)
	}
	sort.SliceStable(data.ByApp, func(i, j int) bool {
		a, b := data.ByApp[i], data.ByApp[j]
		if a.currentBytes != b.currentBytes {
			return a.currentBytes > b.currentBytes
		}
		return a.App < b.App
	})

	data.Totals = adminResourceTotals{
		Current:    formatByteCount(totalCurrent),
		Peak:       formatByteCount(totalPeak),
		GrainCount: len(data.Grains),
	}
	data.HasSamples = len(data.Grains) > 0
	data.Interfaces = buildAdminResourceInterfaces(snap.Interfaces)
	standbyStats := s.StandbyStats()
	data.Standby = adminResourcesStandby{
		Enabled:       standbyEnabled,
		Timeout:       settings.FormatStandbyTimeout(standbyTimeout),
		Running:       standbyStats.Running,
		Sleeping:      standbyStats.Sleeping,
		LastSuspended: standbyStats.LastSuspended,
	}
	if !standbyStats.LastSweep.IsZero() {
		data.Standby.LastSweep = standbyStats.LastSweep.UTC().Format(time.RFC3339)
	}
	s.renderHTML(req, w, http.StatusOK, adminResourcesTmpl, data)
}

// adminResourceInterfaceGrainCap bounds the per-grain rows shown on the page.
// The snapshot carries up to the server's per-grain tracking cap (1024); the
// page shows the busiest handful.
const adminResourceInterfaceGrainCap = 20

// buildAdminResourceInterfaces converts the snapshot's interface counters into
// display rows. Categories keep their fixed order; per-grain rows are sorted by
// requests descending (then grain id) and capped.
func buildAdminResourceInterfaces(st resourcemon.InterfaceStats) adminResourcesInterfaces {
	var out adminResourcesInterfaces
	for _, c := range st.Categories {
		out.Categories = append(out.Categories, adminResourcesInterfaceCategory{
			Interface:     c.Interface,
			Requests:      c.Requests,
			Active:        c.Active,
			RequestBytes:  formatByteCount(c.RequestBytes),
			ResponseBytes: formatByteCount(c.ResponseBytes),
		})
	}
	out.Capnp = adminResourcesCapnp{
		ConnectionsOpen: st.Capnp.ConnectionsOpen,
		InMessages:      st.Capnp.InMessages,
		OutMessages:     st.Capnp.OutMessages,
		InBytes:         formatByteCount(st.Capnp.InBytes),
		OutBytes:        formatByteCount(st.Capnp.OutBytes),
	}
	out.Overflow = adminResourcesInterfaceOverflow{
		Requests:      st.GrainProxyOverflow.Requests,
		Active:        st.GrainProxyOverflow.Active,
		RequestBytes:  formatByteCount(st.GrainProxyOverflow.RequestBytes),
		ResponseBytes: formatByteCount(st.GrainProxyOverflow.ResponseBytes),
	}
	out.TrackedGrains = len(st.Grains)

	grains := append([]resourcemon.InterfaceGrainStats(nil), st.Grains...)
	sort.SliceStable(grains, func(i, j int) bool {
		if grains[i].Requests != grains[j].Requests {
			return grains[i].Requests > grains[j].Requests
		}
		return grains[i].GrainID < grains[j].GrainID
	})
	if len(grains) > adminResourceInterfaceGrainCap {
		grains = grains[:adminResourceInterfaceGrainCap]
	}
	for _, g := range grains {
		out.Grains = append(out.Grains, adminResourcesInterfaceGrain{
			GrainID:       g.GrainID,
			Requests:      g.Requests,
			Active:        g.Active,
			RequestBytes:  formatByteCount(g.RequestBytes),
			ResponseBytes: formatByteCount(g.ResponseBytes),
		})
	}
	out.HasGrains = len(out.Grains) > 0
	return out
}

// formatByteCount renders a byte count in KiB or MiB, mirroring the shell's
// grain usage panel. Values under one MiB are shown in KiB.
func formatByteCount(n uint64) string {
	const mib = 1024 * 1024
	if n >= mib {
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	}
	return fmt.Sprintf("%d KiB", n/1024)
}

// byteCount converts a signed /proc or cgroup size to the non-negative uint64
// formatByteCount expects. Negative values are treated as zero.
func byteCount(v int64) uint64 {
	if v < 0 {
		return 0
	}
	return uint64(v)
}

type adminResourcesData struct {
	Server     adminResourcesServerSummary
	Standby    adminResourcesStandby
	Grains     []adminResourceGrainRow
	Totals     adminResourceTotals
	ByApp      []adminResourceAppRow
	HasSamples bool
	Interfaces adminResourcesInterfaces
}

// adminResourcesStandby is the standby diagnostics summary (M17-11 R3):
// server-wide policy, current running/asleep counts and the last sweep result.
type adminResourcesStandby struct {
	Enabled       bool
	Timeout       string
	Running       int
	Sleeping      int
	LastSweep     string
	LastSuspended int
}

type adminResourcesInterfaces struct {
	Categories    []adminResourcesInterfaceCategory
	Capnp         adminResourcesCapnp
	Grains        []adminResourcesInterfaceGrain
	Overflow      adminResourcesInterfaceOverflow
	HasGrains     bool
	TrackedGrains int
}

type adminResourcesInterfaceCategory struct {
	Interface     string
	Requests      uint64
	Active        int64
	RequestBytes  string
	ResponseBytes string
}

type adminResourcesInterfaceGrain struct {
	GrainID       string
	Requests      uint64
	Active        int64
	RequestBytes  string
	ResponseBytes string
}

type adminResourcesInterfaceOverflow struct {
	Requests      uint64
	Active        int64
	RequestBytes  string
	ResponseBytes string
}

type adminResourcesCapnp struct {
	ConnectionsOpen int64
	InMessages      uint64
	OutMessages     uint64
	InBytes         string
	OutBytes        string
}

type adminResourcesServerSummary struct {
	ProcessAvailable bool
	SmapsAvailable   bool
	RSS              string
	PSS              string
	HWM              string
	HeapAlloc        string
	HeapInuse        string
	HeapSys          string
	Goroutines       int
	GCCycles         uint32
	CgroupAvailable  bool
	CgroupCurrent    string
	CgroupUnlimited  bool
	CgroupMax        string
	Containers       int
	GrainSessions    int
	DebugRings       int
	DebugRingBytes   string
}

type adminResourceGrainRow struct {
	ID             string
	Title          string
	Owner          string
	OwnerName      string
	AppID          string
	PackageID      string
	AppLabel       string
	Running        bool
	Sleeping       bool
	Pending        bool
	Final          bool
	Current        string
	Peak           string
	Limit          string
	LimitUnlimited bool
	Anon           string
	File           string
	EventsMax      uint64
	EventsOOMKill  uint64
	SampleCount    int
	LastSample     string

	currentBytes uint64
}

type adminResourceTotals struct {
	Current    string
	Peak       string
	GrainCount int
}

type adminResourceAppRow struct {
	App     string
	Grains  int
	Current string
	Peak    string

	currentBytes uint64
	peakBytes    uint64
}

var adminResourcesTmpl = parsePage("admin-resources", templateSource("admin-resources"))
