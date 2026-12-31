package servermain

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/diskquota"
	"zenhack.net/go/tempest/internal/server/settings"
)

// auditActionGrainLimits records an admin changing a grain's per-grain cgroup
// or disk overrides (M6-05a, M6-05b).
const auditActionGrainLimits = "grain.limits"

// adminGrainRow is one grain on /admin/grains.
type adminGrainRow struct {
	ID              string
	Title           string
	Owner           string
	OwnerName       string
	MemoryMax       string
	CPUMax          string
	DiskQuota       string
	DiskUsed        uint64
	DefaultMem      string
	DefaultCPU      string
	StandbyTimeout  string
	StandbyDisabled string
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

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin grains: beginning transaction", "error", err)
		http.Error(w, "could not load the grain list", http.StatusInternalServerError)
		return
	}
	rows, ownerNames, err := loadGrainRowsWithOwners(tx)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin grains: loading grains with owners", "error", err)
		http.Error(w, "could not load the grain list", http.StatusInternalServerError)
		return
	}
	standbyOverrides, err := tx.AllGrainStandby()
	if err != nil {
		tx.Rollback()
		s.log.Error("admin grains: loading standby overrides", "error", err)
		http.Error(w, "could not load the grain list", http.StatusInternalServerError)
		return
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
	standbyEnabled, standbyTimeout := s.standbyServerDefaults()

	data := adminGrainsData{
		CSRFToken:             csrfToken,
		DefaultMem:            defaultMem,
		DefaultCPU:            defaultCPU,
		DefaultPids:           s.settings.GetString("PIDS_MAX"),
		DefaultDisk:           diskQuotaSetting(s.settings, s.log),
		DefaultStandby:        settings.FormatStandbyTimeout(standbyTimeout),
		DefaultStandbyEnabled: standbyEnabled,
		DefaultStandbyTimeout: standbyTimeout,
	}
	for _, row := range rows {
		o := standbyOverrides[row.ID]
		standbyTimeoutText := ""
		if o.TimeoutSeconds != nil {
			standbyTimeoutText = settings.FormatStandbyTimeout(time.Duration(*o.TimeoutSeconds) * time.Second)
		}
		standbyDisabledText := ""
		if o.Disabled != nil {
			if *o.Disabled {
				standbyDisabledText = "disabled"
			} else {
				standbyDisabledText = "enabled"
			}
		}
		data.Grains = append(data.Grains, adminGrainRow{
			ID:              string(row.ID),
			Title:           row.Title,
			Owner:           string(row.Owner),
			OwnerName:       ownerNames[row.Owner],
			MemoryMax:       row.MemoryMax,
			CPUMax:          row.CPUMax,
			DiskQuota:       row.DiskQuota,
			DiskUsed:        row.DiskUsed,
			DefaultMem:      defaultMem,
			DefaultCPU:      defaultCPU,
			StandbyTimeout:  standbyTimeoutText,
			StandbyDisabled: standbyDisabledText,
		})
	}
	s.renderHTML(req, w, http.StatusOK, adminGrainsTmpl, data)
}

type adminGrainsData struct {
	CSRFToken             string
	DefaultMem            string
	DefaultCPU            string
	DefaultPids           string
	DefaultDisk           string
	DefaultStandby        string
	DefaultStandbyEnabled bool
	DefaultStandbyTimeout time.Duration
	Grains                []adminGrainRow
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

	// Standby override fields are optional so existing limits-only posts keep
	// an existing standby override untouched (M17-11).
	standbyTimeoutRaw, hasStandbyTimeout := req.PostForm["standbyTimeout"]
	standbyDisabledRaw, hasStandbyDisabled := req.PostForm["standbyDisabled"]
	updateStandby := hasStandbyTimeout || hasStandbyDisabled
	var standbyOverride database.GrainStandbyOverride
	if hasStandbyTimeout {
		raw := strings.TrimSpace(standbyTimeoutRaw[0])
		if raw != "" {
			d, err := settings.ParseStandbyOverride(raw)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			secs := int64(d / time.Second)
			standbyOverride.TimeoutSeconds = &secs
		}
	}
	if hasStandbyDisabled {
		switch strings.TrimSpace(standbyDisabledRaw[0]) {
		case "", "inherit":
			standbyOverride.Disabled = nil
		case "disabled":
			v := true
			standbyOverride.Disabled = &v
		case "enabled":
			v := false
			standbyOverride.Disabled = &v
		default:
			http.Error(w, "standbyDisabled must be inherit, disabled or enabled", http.StatusBadRequest)
			return
		}
	}

	tx, err := s.db.BeginWriteTx(req.Context())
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
	oldStandby, err := tx.GrainStandby(grainID)
	if err != nil {
		if errors.Is(err, database.ErrNoSuchGrain) {
			http.Error(w, "no such grain", http.StatusNotFound)
			return
		}
		s.log.Error("admin grain limits: reading current standby override", "error", err)
		http.Error(w, "could not save the limits", http.StatusInternalServerError)
		return
	}
	// A partial post that names only one standby field keeps the other field
	// as it was stored.
	if updateStandby {
		if !hasStandbyTimeout {
			standbyOverride.TimeoutSeconds = oldStandby.TimeoutSeconds
		}
		if !hasStandbyDisabled {
			standbyOverride.Disabled = oldStandby.Disabled
		}
	}
	standbyChanged := updateStandby && !standbyOverridesEqual(oldStandby, standbyOverride)
	if oldMem == mem && oldCPU == cpu && oldRec.DiskQuota == disk && !standbyChanged {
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
	if standbyChanged {
		if err := tx.SetGrainStandby(grainID, standbyOverride); err != nil {
			s.log.Error("admin grain limits: storing standby override", "error", err)
			http.Error(w, "could not save the limits", http.StatusInternalServerError)
			return
		}
	}
	detail := fmt.Sprintf("memoryMax=%q cpuMax=%q diskQuota=%q", mem, cpu, disk)
	if standbyChanged {
		timeoutText, disabledText := formatStandbyOverrideForAudit(standbyOverride)
		detail += fmt.Sprintf(" standbyTimeout=%q standbyDisabled=%q", timeoutText, disabledText)
	}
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

var adminGrainsTmpl = parsePage("admin-grains", templateSource("admin-grains"))

// standbyOverridesEqual compares two stored standby overrides field by field.
func standbyOverridesEqual(a, b database.GrainStandbyOverride) bool {
	if (a.TimeoutSeconds == nil) != (b.TimeoutSeconds == nil) {
		return false
	}
	if a.TimeoutSeconds != nil && *a.TimeoutSeconds != *b.TimeoutSeconds {
		return false
	}
	if (a.Disabled == nil) != (b.Disabled == nil) {
		return false
	}
	if a.Disabled != nil && *a.Disabled != *b.Disabled {
		return false
	}
	return true
}

// formatStandbyOverrideForAudit renders the two override fields as the short
// strings the grain.limits audit detail carries.
func formatStandbyOverrideForAudit(o database.GrainStandbyOverride) (timeout, disabled string) {
	if o.TimeoutSeconds != nil {
		timeout = settings.FormatStandbyTimeout(time.Duration(*o.TimeoutSeconds) * time.Second)
	}
	if o.Disabled != nil {
		if *o.Disabled {
			disabled = "disabled"
		} else {
			disabled = "enabled"
		}
	}
	return timeout, disabled
}
