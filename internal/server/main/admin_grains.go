package servermain

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/diskquota"
)

// auditActionGrainLimits records an admin changing a grain's per-grain cgroup
// or disk overrides (M6-05a, M6-05b).
const auditActionGrainLimits = "grain.limits"

// adminGrainRow is one grain on /admin/grains.
type adminGrainRow struct {
	ID         string
	Title      string
	Owner      string
	OwnerName  string
	MemoryMax  string
	CPUMax     string
	DiskQuota  string
	DiskUsed   uint64
	DefaultMem string
	DefaultCPU string
}

// handleAdminGrains implements GET /admin/grains: every grain with its stored
// cgroup overrides and the server-wide defaults they fall back to.
func (s *server) handleAdminGrains(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin grains: reading CSRF token", "error", err)
		http.Error(w, "could not load the grain list", http.StatusInternalServerError)
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin grains: beginning transaction", "error", err)
		http.Error(w, "could not load the grain list", http.StatusInternalServerError)
		return
	}
	rows, err := tx.ListGrainsWithLimits()
	if err != nil {
		tx.Rollback()
		s.log.Error("admin grains: listing grains", "error", err)
		http.Error(w, "could not load the grain list", http.StatusInternalServerError)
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
			s.log.Error("admin grains: reading grain owner", "error", err)
			http.Error(w, "could not load the grain list", http.StatusInternalServerError)
			return
		}
		ownerNames[row.Owner] = name
	}
	tx.Rollback()

	defaults := cgroup.DefaultLimits()
	defaultMem := defaults.MemoryMax
	defaultCPU := defaults.CPUMax
	if v := strings.TrimSpace(s.settings.GetString("MEMORY_MAX")); v != "" {
		defaultMem = v
	}
	if v := strings.TrimSpace(s.settings.GetString("CPU_MAX")); v != "" {
		defaultCPU = v
	}

	data := adminGrainsData{
		CSRFToken:   csrfToken,
		DefaultMem:  defaultMem,
		DefaultCPU:  defaultCPU,
		DefaultPids: s.settings.GetString("PIDS_MAX"),
		DefaultDisk: diskQuotaSetting(s.settings, s.log),
	}
	for _, row := range rows {
		data.Grains = append(data.Grains, adminGrainRow{
			ID:         string(row.ID),
			Title:      row.Title,
			Owner:      string(row.Owner),
			OwnerName:  ownerNames[row.Owner],
			MemoryMax:  row.MemoryMax,
			CPUMax:     row.CPUMax,
			DiskQuota:  row.DiskQuota,
			DiskUsed:   row.DiskUsed,
			DefaultMem: defaultMem,
			DefaultCPU: defaultCPU,
		})
	}
	renderHTML(w, http.StatusOK, adminGrainsTmpl, data)
}

type adminGrainsData struct {
	CSRFToken   string
	DefaultMem  string
	DefaultCPU  string
	DefaultPids string
	DefaultDisk string
	Grains      []adminGrainRow
}

// handleAdminGrainLimits implements POST /admin/grains/{id}/limits. It stores
// the per-grain memoryMax/cpuMax overrides (blank clears one, reverting to the
// server default), validates them, and writes one grain.limits audit row when
// anything changed.
func (s *server) handleAdminGrainLimits(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	if grainID == "" {
		http.Error(w, "missing grain id", http.StatusBadRequest)
		return
	}
	if err := req.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return
	}
	mem := strings.TrimSpace(req.PostForm.Get("memoryMax"))
	cpu := strings.TrimSpace(req.PostForm.Get("cpuMax"))
	disk := strings.TrimSpace(req.PostForm.Get("diskQuota"))
	if mem != "" {
		if err := cgroup.ValidateMemoryMax(mem); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if cpu != "" {
		if err := cgroup.ValidateCPUMax(cpu); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if disk != "" {
		if err := diskquota.ValidateQuota(disk); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin grain limits: beginning transaction", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	oldMem, oldCPU, err := tx.GrainLimits(grainID)
	if err != nil {
		if errors.Is(err, database.ErrNoSuchGrain) {
			http.Error(w, "no such grain", http.StatusNotFound)
			return
		}
		s.log.Error("admin grain limits: reading current limits", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	oldRec, err := tx.GrainDisk(grainID)
	if err != nil {
		s.log.Error("admin grain limits: reading current disk quota", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	if oldMem == mem && oldCPU == cpu && oldRec.DiskQuota == disk {
		http.Redirect(w, req, "/admin/grains", http.StatusSeeOther)
		return
	}
	if err := tx.SetGrainLimits(grainID, mem, cpu); err != nil {
		s.log.Error("admin grain limits: storing limits", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	if err := tx.SetGrainDiskQuota(grainID, disk); err != nil {
		s.log.Error("admin grain limits: storing disk quota", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	detail := fmt.Sprintf("memoryMax=%q cpuMax=%q diskQuota=%q", mem, cpu, disk)
	if err := s.writeAudit(tx, actor, auditActionGrainLimits, string(grainID), detail); err != nil {
		s.log.Error("admin grain limits: audit", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin grain limits: commit", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	// M6-05b: apply a changed disk quota to the grain's project quota now
	// (best-effort; the size-check pass would otherwise apply it within one
	// tick).
	s.applyGrainDiskQuotaLimit(grainID)
	http.Redirect(w, req, "/admin/grains", http.StatusSeeOther)
}

var adminGrainsTmpl = template.Must(template.New("admin-grains").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Grain limits</title>
</head>
<body>
<h1>Grain resource limits</h1>
<p><a href="/admin">Administration</a></p>
<p>Server defaults: memory <code>{{.DefaultMem}}</code>, CPU <code>{{.DefaultCPU}}</code>,
PIDs <code>{{.DefaultPids}}</code>, disk quota <code>{{.DefaultDisk}}</code> bytes
(<code>max</code> = unlimited). A blank override uses the server default.
Cgroup limits apply when a grain's container next starts; disk usage is
re-measured every 5 minutes and the disk quota is applied when it is saved (or
on the next pass).</p>
<table>
<thead><tr>
  <th>Grain</th><th>Owner</th><th>memory.max</th><th>cpu.max</th><th>diskQuota</th><th></th>
</tr></thead>
<tbody>
{{range .Grains}}
<tr>
  <td>{{.Title}} <code>{{.ID}}</code></td>
  <td>{{.OwnerName}} <code>{{.Owner}}</code></td>
  <td colspan="4">
    <form action="/admin/grains/{{.ID}}/limits" method="post">
      <input type="hidden" name="csrf" value="{{$.CSRFToken}}" />
      <label>memory.max
        <input type="text" name="memoryMax" value="{{.MemoryMax}}" placeholder="{{.DefaultMem}}" />
      </label>
      <label>cpu.max
        <input type="text" name="cpuMax" value="{{.CPUMax}}" placeholder="{{.DefaultCPU}}" />
      </label>
      <label>diskQuota
        <input type="text" name="diskQuota" value="{{.DiskQuota}}" placeholder="{{$.DefaultDisk}}" />
      </label>
      <button type="submit">Save</button>
    </form>
    <div>measured disk usage: <code>{{.DiskUsed}}</code> bytes</div>
  </td>
</tr>
{{else}}
<tr><td colspan="6">No grains.</td></tr>
{{end}}
</tbody>
</table>
</body>
</html>
`))
