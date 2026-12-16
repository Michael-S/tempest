package servermain

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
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

	snap := s.Snapshot()

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin resources: beginning transaction", "error", err)
		http.Error(w, "could not load the resource overview", http.StatusInternalServerError)
		return
	}
	rows, err := tx.ListGrainsWithLimits()
	if err != nil {
		tx.Rollback()
		s.log.Error("admin resources: listing grains", "error", err)
		http.Error(w, "could not load the resource overview", http.StatusInternalServerError)
		return
	}
	ownerNames := make(map[types.AccountID]string)
	for _, row := range rows {
		if _, done := ownerNames[row.Owner]; done {
			continue
		}
		name := string(row.Owner)
		account, err := tx.AccountByID(row.Owner)
		if err == nil && account.DisplayName != "" {
			name = account.DisplayName
		} else if err != nil && !errors.Is(err, database.ErrNoSuchAccount) {
			tx.Rollback()
			s.log.Error("admin resources: reading grain owner", "error", err)
			http.Error(w, "could not load the resource overview", http.StatusInternalServerError)
			return
		}
		ownerNames[row.Owner] = name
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
		if len(hist) == 0 && !isRunning {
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
			latest := hist[len(hist)-1]
			gr.Final = latest.Final
			gr.currentBytes = latest.Usage.MemoryCurrent
			gr.LimitUnlimited = latest.Usage.MemoryMax == 0
			gr.Limit = formatByteCount(latest.Usage.MemoryMax)
			gr.Anon = formatByteCount(latest.Usage.MemoryAnon)
			gr.File = formatByteCount(latest.Usage.MemoryFile)
			gr.EventsMax = latest.Usage.MemoryEventsMax
			gr.EventsOOMKill = latest.Usage.MemoryEventsOOMKill
			gr.LastSample = latest.At.UTC().Format(time.RFC3339)
			for _, sample := range hist {
				if sample.Usage.MemoryPeak > peak {
					peak = sample.Usage.MemoryPeak
				}
			}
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
	renderHTML(req, w, http.StatusOK, adminResourcesTmpl, data)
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
	Grains     []adminResourceGrainRow
	Totals     adminResourceTotals
	ByApp      []adminResourceAppRow
	HasSamples bool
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

var adminResourcesTmpl = parsePage("admin-resources", `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>{{T "admin.resources.title"}}</title>
</head>
<body>
<h1>{{T "admin.resources.heading"}}</h1>
<p><a href="/admin">{{T "nav.administration"}}</a></p>
<h2>{{T "admin.resources.server"}}</h2>
<ul>
{{if .Server.ProcessAvailable}}
  <li>{{T "admin.resources.rss"}}: {{.Server.RSS}}</li>
  <li>{{T "admin.resources.hwm"}}: {{.Server.HWM}}</li>
  {{if .Server.SmapsAvailable}}<li>{{T "admin.resources.pss"}}: {{.Server.PSS}}</li>{{end}}
{{else}}
  <li>{{T "admin.resources.process_unavailable"}}</li>
{{end}}
  <li>{{T "admin.resources.go_heap"}}: {{.Server.HeapAlloc}} / {{.Server.HeapInuse}} / {{.Server.HeapSys}}</li>
  <li>{{T "admin.resources.goroutines"}}: {{.Server.Goroutines}}</li>
  <li>{{T "admin.resources.gc_cycles"}}: {{.Server.GCCycles}}</li>
  <li>{{T "admin.resources.service_cgroup"}}: {{if .Server.CgroupAvailable}}{{.Server.CgroupCurrent}} / {{if .Server.CgroupUnlimited}}{{T "grain.unlimited"}}{{else}}{{.Server.CgroupMax}}{{end}}{{else}}{{T "admin.resources.unavailable"}}{{end}}</li>
  <li>{{T "admin.resources.containers"}}: {{.Server.Containers}}</li>
  <li>{{T "admin.resources.grain_sessions"}}: {{.Server.GrainSessions}}</li>
  <li>{{T "admin.resources.debug_rings"}}: {{.Server.DebugRings}} / {{.Server.DebugRingBytes}}</li>
</ul>
<h2>{{T "admin.resources.grains"}}</h2>
{{if .HasSamples}}
<table>
<thead><tr>
  <th>{{T "admin.col.grain"}}</th>
  <th>{{T "admin.col.owner"}}</th>
  <th>{{T "admin.col.app"}}</th>
  <th>{{T "admin.resources.col.status"}}</th>
  <th>{{T "admin.resources.col.current"}}</th>
  <th>{{T "admin.resources.col.peak"}}</th>
  <th>{{T "admin.resources.col.limit"}}</th>
  <th>{{T "admin.resources.col.anon_file"}}</th>
  <th>{{T "admin.resources.col.events"}}</th>
  <th>{{T "admin.resources.col.samples"}}</th>
  <th>{{T "admin.resources.col.last"}}</th>
</tr></thead>
<tbody>
{{range .Grains}}
<tr>
  <td><a href="/admin/grains/{{.ID}}/resources">{{.Title}}</a> <code>{{.ID}}</code></td>
  <td>{{.OwnerName}}</td>
  <td>{{.AppLabel}}</td>
  <td>{{if .Pending}}{{T "admin.resources.status_pending"}}{{else if .Final}}{{T "admin.resources.status_final"}}{{else if .Running}}{{T "admin.resources.status_running"}}{{else}}{{T "admin.resources.status_stopped"}}{{end}}</td>
  <td>{{.Current}}</td>
  <td>{{.Peak}}</td>
  <td>{{if .Pending}}{{T "admin.resources.unavailable"}}{{else if .LimitUnlimited}}{{T "grain.unlimited"}}{{else}}{{.Limit}}{{end}}</td>
  <td>{{.Anon}} / {{.File}}</td>
  <td>{{.EventsMax}} / {{.EventsOOMKill}}</td>
  <td>{{.SampleCount}}</td>
  <td>{{.LastSample}}</td>
</tr>
{{end}}
</tbody>
</table>
<p>{{T "admin.resources.totals_note"}} {{T "admin.resources.totals" .Totals.Current .Totals.Peak .Totals.GrainCount}}</p>
<h2>{{T "admin.resources.by_app"}}</h2>
<table>
<thead><tr>
  <th>{{T "admin.col.app"}}</th>
  <th>{{T "admin.resources.col.count"}}</th>
  <th>{{T "admin.resources.col.current"}}</th>
  <th>{{T "admin.resources.col.peak"}}</th>
</tr></thead>
<tbody>
{{range .ByApp}}
<tr>
  <td>{{.App}}</td>
  <td>{{.Grains}}</td>
  <td>{{.Current}}</td>
  <td>{{.Peak}}</td>
</tr>
{{end}}
</tbody>
</table>
{{else}}
<p>{{T "admin.resources.empty"}}</p>
{{end}}
<p>{{T "admin.resources.links_hint"}}</p>
<p><a href="/admin/grains">{{T "admin.grains.title"}}</a></p>
</body>
</html>
`)
