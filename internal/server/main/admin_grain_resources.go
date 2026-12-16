package servermain

import (
	"errors"
	"net/http"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/resourcemon"
)

// handleAdminGrainResources implements GET /admin/grains/{id}/resources
// (M9-05): a read-only admin diagnostic page showing one grain's latest
// memory sample and a live PSS/RSS breakdown of the processes in its cgroup.
// It writes no audit rows and holds no database transaction while reading
// /proc or the sampler.
func (s *server) handleAdminGrainResources(w http.ResponseWriter, req *http.Request) {
	_, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	if grainID == "" {
		http.Error(w, "missing grain id", http.StatusBadRequest)
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin grain resources: beginning transaction", "error", err)
		http.Error(w, "could not load the grain resources", http.StatusInternalServerError)
		return
	}
	info, err := tx.GrainInfo(grainID)
	if err != nil {
		tx.Rollback()
		if errors.Is(err, database.ErrNoSuchGrain) {
			http.Error(w, "no such grain", http.StatusNotFound)
			return
		}
		s.log.Error("admin grain resources: reading grain", "error", err)
		http.Error(w, "could not load the grain resources", http.StatusInternalServerError)
		return
	}
	appID, appVersion, packageID, err := tx.GrainAppInfo(grainID)
	if err != nil && !errors.Is(err, database.ErrNoSuchGrain) {
		tx.Rollback()
		s.log.Error("admin grain resources: reading grain app info", "error", err)
		http.Error(w, "could not load the grain resources", http.StatusInternalServerError)
		return
	}
	ownerName := info.Owner
	if account, err := tx.AccountByID(types.AccountID(info.Owner)); err == nil && account.DisplayName != "" {
		ownerName = account.DisplayName
	} else if err != nil && !errors.Is(err, database.ErrNoSuchAccount) {
		tx.Rollback()
		s.log.Error("admin grain resources: reading grain owner", "error", err)
		http.Error(w, "could not load the grain resources", http.StatusInternalServerError)
		return
	}
	tx.Rollback()

	data := adminGrainResourcesData{
		ID:         string(grainID),
		Title:      info.Title,
		Owner:      info.Owner,
		OwnerName:  ownerName,
		AppID:      appID,
		AppVersion: appVersion,
		PackageID:  string(packageID),
	}

	if s.resources != nil {
		if hist := s.resources.history(grainID); len(hist) > 0 {
			latest := hist[len(hist)-1]
			var peak uint64
			for _, sample := range hist {
				if sample.Usage.MemoryPeak > peak {
					peak = sample.Usage.MemoryPeak
				}
			}
			data.HasSample = true
			data.Final = latest.Final
			data.Current = formatByteCount(latest.Usage.MemoryCurrent)
			data.Peak = formatByteCount(peak)
			data.LimitUnlimited = latest.Usage.MemoryMax == 0
			data.Limit = formatByteCount(latest.Usage.MemoryMax)
			data.Anon = formatByteCount(latest.Usage.MemoryAnon)
			data.File = formatByteCount(latest.Usage.MemoryFile)
			data.EventsMax = latest.Usage.MemoryEventsMax
			data.EventsOOMKill = latest.Usage.MemoryEventsOOMKill
			data.SampleCount = len(hist)
			data.LastSample = latest.At.UTC().Format(time.RFC3339)
		}
	}

	breakdown, err := resourcemon.ReadGrainProcesses(grainID)
	if err != nil {
		// An invalid or unreadable grain cgroup is a missing cgroup for this
		// diagnostic page, not a 500: show the unavailable wording.
		s.log.Debug("admin grain resources: reading grain processes", "grainID", grainID, "error", err)
	} else {
		data.ProcessAvailable = breakdown.Available
		data.TotalPSS = formatByteCount(breakdown.TotalPSSBytes)
		data.TotalRSS = formatByteCount(breakdown.TotalRSSBytes)
		for _, p := range breakdown.Processes {
			data.Processes = append(data.Processes, adminGrainProcessRow{
				PID:     p.PID,
				Name:    p.Name,
				Command: p.Command,
				PSS:     formatByteCount(p.PSSBytes),
				RSS:     formatByteCount(p.RSSBytes),
				Private: formatByteCount(p.PrivateBytes),
			})
		}
	}

	renderHTML(req, w, http.StatusOK, adminGrainResourcesTmpl, data)
}

type adminGrainResourcesData struct {
	ID         string
	Title      string
	Owner      string
	OwnerName  string
	AppID      string
	AppVersion uint32
	PackageID  string

	HasSample      bool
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

	ProcessAvailable bool
	Processes        []adminGrainProcessRow
	TotalPSS         string
	TotalRSS         string
}

type adminGrainProcessRow struct {
	PID     int
	Name    string
	Command string
	PSS     string
	RSS     string
	Private string
}

var adminGrainResourcesTmpl = parsePage("admin-grain-resources", `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>{{T "admin.grain_resources.title"}}</title>
</head>
<body>
<h1>{{T "admin.grain_resources.heading"}}</h1>
<p><a href="/admin">{{T "nav.administration"}}</a></p>
<h2>{{T "admin.col.grain"}}: {{.Title}} <code>{{.ID}}</code></h2>
<ul>
  <li>{{T "admin.col.owner"}}: {{.OwnerName}}</li>
  {{if .AppID}}<li>{{T "admin.col.app"}}: {{.AppID}}</li>{{end}}
  {{if .PackageID}}<li>{{T "admin.col.package"}}: {{.PackageID}}</li>{{end}}
</ul>
<h2>{{T "admin.grain_resources.latest"}}</h2>
{{if .HasSample}}
<ul>
  <li>{{T "admin.resources.col.current"}}: {{.Current}}</li>
  <li>{{T "admin.resources.col.peak"}}: {{.Peak}}</li>
  <li>{{T "admin.resources.col.limit"}}: {{if .LimitUnlimited}}{{T "grain.unlimited"}}{{else}}{{.Limit}}{{end}}</li>
  <li>{{T "admin.resources.col.anon_file"}}: {{.Anon}} / {{.File}}</li>
  <li>{{T "admin.resources.col.events"}}: {{.EventsMax}} / {{.EventsOOMKill}}</li>
  <li>{{T "admin.resources.col.samples"}}: {{.SampleCount}}</li>
  <li>{{T "admin.resources.col.last"}}: {{.LastSample}}</li>
</ul>
{{else}}
<p>{{T "admin.grain_resources.no_sample"}}</p>
{{end}}
<h2>{{T "admin.grain_resources.processes"}}</h2>
{{if .ProcessAvailable}}
{{if .Processes}}
<table>
<thead><tr>
  <th>{{T "admin.grain_resources.pid"}}</th>
  <th>{{T "admin.grain_resources.name"}}</th>
  <th>{{T "admin.grain_resources.command"}}</th>
  <th>{{T "admin.grain_resources.pss"}}</th>
  <th>{{T "admin.grain_resources.rss"}}</th>
  <th>{{T "admin.grain_resources.private"}}</th>
</tr></thead>
<tbody>
{{range .Processes}}
<tr>
  <td>{{.PID}}</td>
  <td>{{.Name}}</td>
  <td><code>{{.Command}}</code></td>
  <td>{{.PSS}}</td>
  <td>{{.RSS}}</td>
  <td>{{.Private}}</td>
</tr>
{{end}}
</tbody>
</table>
<p>{{T "admin.grain_resources.total"}}: {{T "admin.grain_resources.pss"}} {{.TotalPSS}} / {{T "admin.grain_resources.rss"}} {{.TotalRSS}}</p>
{{else}}
<p>{{T "admin.grain_resources.empty"}}</p>
{{end}}
{{else}}
<p>{{T "admin.grain_resources.unavailable"}}</p>
{{end}}
<p>{{T "admin.grain_resources.note"}}</p>
<p><a href="/admin/resources">{{T "admin.resources.title"}}</a></p>
<p><a href="/admin/grains">{{T "admin.grains.title"}}</a></p>
</body>
</html>
`)
