package servermain

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
)

// Shell bridge grain panel endpoints (M12-09).
//
// The debug log, usage snapshot, offered/saved capability listing and
// capability revoke endpoints mirror the capnp UiView.Controller methods. Every
// handler calls the controller helpers extracted from those methods, so
// authorization and side effects (audit rows, MainView.drop) are shared rather
// than duplicated.

// shellDebugLogLineDTO is one line of a grain's output log. Time is Unix
// milliseconds, the same value as the capnp LogLine.time field (0 when the
// line has no timestamp).
type shellDebugLogLineDTO struct {
	Seq    uint64 `json:"seq"`
	Stream string `json:"stream"`
	Time   uint64 `json:"time"`
	Text   string `json:"text"`
}

type shellDebugLogResponse struct {
	Lines   []shellDebugLogLineDTO `json:"lines"`
	NextSeq uint64                 `json:"nextSeq"`
}

// shellUsageDTO is the JSON copy of external.GrainUsage (M6-05a/M6-05b/M9-02)
// plus disk status. SampledAt is RFC3339 or empty when no sample exists.
type shellUsageDTO struct {
	Available           bool   `json:"available"`
	MemoryCurrent       uint64 `json:"memoryCurrent"`
	MemoryMax           uint64 `json:"memoryMax"`
	CPUUsageUsec        uint64 `json:"cpuUsageUsec"`
	CPUMaxQuota         uint64 `json:"cpuMaxQuota"`
	CPUMaxPeriod        uint64 `json:"cpuMaxPeriod"`
	PidsCurrent         uint64 `json:"pidsCurrent"`
	PidsMax             uint64 `json:"pidsMax"`
	DiskUsedBytes       uint64 `json:"diskUsedBytes"`
	DiskQuotaBytes      uint64 `json:"diskQuotaBytes"`
	DiskOverQuota       bool   `json:"diskOverQuota"`
	DiskQuotaEnforced   bool   `json:"diskQuotaEnforced"`
	MemoryPeak          uint64 `json:"memoryPeak"`
	MemoryAnon          uint64 `json:"memoryAnon"`
	MemoryFile          uint64 `json:"memoryFile"`
	MemoryKernel        uint64 `json:"memoryKernel"`
	MemorySlab          uint64 `json:"memorySlab"`
	MemorySock          uint64 `json:"memorySock"`
	MemoryShmem         uint64 `json:"memoryShmem"`
	MemoryEventsHigh    uint64 `json:"memoryEventsHigh"`
	MemoryEventsMax     uint64 `json:"memoryEventsMax"`
	MemoryEventsOom     uint64 `json:"memoryEventsOom"`
	MemoryEventsOomKill uint64 `json:"memoryEventsOomKill"`
	SampledAt           string `json:"sampledAt"`
}

type shellOfferedTagDTO struct {
	ID             string   `json:"id"`
	InterfaceName  string   `json:"interfaceName"`
	CanonicalURL   string   `json:"canonicalUrl"`
	Authentication string   `json:"authentication"`
	OAuthRequired  bool     `json:"oauthRequired"`
	OAuthScopes    []string `json:"oauthScopes"`
	Unreadable     bool     `json:"unreadable"`
}

type shellOfferedCapabilityDTO struct {
	Quality string               `json:"quality"`
	Tags    []shellOfferedTagDTO `json:"tags"`
}

type shellSavedCapabilityDTO struct {
	TokenHashPrefix string `json:"tokenHashPrefix"`
	Label           string `json:"label"`
	Kind            string `json:"kind"`
	Created         uint64 `json:"created"`
	ProviderGrainID string `json:"providerGrainId"`
	ProviderRole    string `json:"providerRole"`
}

type shellCapabilitiesResponse struct {
	Offered []shellOfferedCapabilityDTO `json:"offered"`
	Saved   []shellSavedCapabilityDTO   `json:"saved"`
}

type shellRevokeCapabilityRequest struct {
	TokenHashPrefix string `json:"tokenHashPrefix"`
}

type shellRevokeCapabilityResponse struct {
	Ok      bool   `json:"ok"`
	Message string `json:"message"`
}

// writeShellPanelError maps a controller helper error to the bridge status
// contract and logs unexpected failures generically.
func (s *server) writeShellPanelError(
	w http.ResponseWriter,
	grainID types.GrainID,
	action string,
	err error,
) {
	status, message := shellErrorStatus(err)
	if status == http.StatusInternalServerError {
		s.log.Error("shell "+action, "grain", grainID, "error", err)
	}
	s.writeJSONError(w, status, message)
}

// handleShellDebugLog implements GET /shell/api/grains/{id}/debug-log?sinceSeq=N.
func (s *server) handleShellDebugLog(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	var since uint64
	if raw := req.URL.Query().Get("sinceSeq"); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			s.writeJSONError(w, http.StatusBadRequest, "sinceSeq must be a non-negative integer")
			return
		}
		since = v
	}

	lines, next, err := s.shellGrainController(sess, id).debugLogSince(req.Context(), since)
	if err != nil {
		s.writeShellPanelError(w, id, "debug log", err)
		return
	}
	out := make([]shellDebugLogLineDTO, len(lines))
	for i, line := range lines {
		var at uint64
		if !line.Time.IsZero() {
			at = uint64(line.Time.UnixMilli())
		}
		out[i] = shellDebugLogLineDTO{
			Seq:    line.Seq,
			Stream: line.Stream,
			Time:   at,
			Text:   line.Text,
		}
	}
	s.writeJSON(w, http.StatusOK, shellDebugLogResponse{Lines: out, NextSeq: next})
}

// handleShellUsage implements GET /shell/api/grains/{id}/usage.
func (s *server) handleShellUsage(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	usage, disk, err := s.shellGrainController(sess, id).usageSnapshot(req.Context())
	if err != nil {
		s.writeShellPanelError(w, id, "usage", err)
		return
	}
	sampledAt := ""
	if usage.Available && !usage.SampledAt.IsZero() {
		sampledAt = usage.SampledAt.UTC().Format(time.RFC3339)
	}
	s.writeJSON(w, http.StatusOK, shellUsageDTO{
		Available:           usage.Available,
		MemoryCurrent:       usage.MemoryCurrent,
		MemoryMax:           usage.MemoryMax,
		CPUUsageUsec:        usage.CPUUsageUsec,
		CPUMaxQuota:         usage.CPUMaxQuota,
		CPUMaxPeriod:        usage.CPUMaxPeriod,
		PidsCurrent:         usage.PidsCurrent,
		PidsMax:             usage.PidsMax,
		DiskUsedBytes:       disk.UsedBytes,
		DiskQuotaBytes:      disk.QuotaBytes,
		DiskOverQuota:       disk.OverQuota,
		DiskQuotaEnforced:   disk.Enforced,
		MemoryPeak:          usage.MemoryPeak,
		MemoryAnon:          usage.MemoryAnon,
		MemoryFile:          usage.MemoryFile,
		MemoryKernel:        usage.MemoryKernel,
		MemorySlab:          usage.MemorySlab,
		MemorySock:          usage.MemorySock,
		MemoryShmem:         usage.MemoryShmem,
		MemoryEventsHigh:    usage.MemoryEventsHigh,
		MemoryEventsMax:     usage.MemoryEventsMax,
		MemoryEventsOom:     usage.MemoryEventsOOM,
		MemoryEventsOomKill: usage.MemoryEventsOOMKill,
		SampledAt:           sampledAt,
	})
}

// handleShellCapabilities implements GET /shell/api/grains/{id}/capabilities.
func (s *server) handleShellCapabilities(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	offered, saved, err := s.shellGrainController(sess, id).listCapabilities(req.Context())
	if err != nil {
		s.writeShellPanelError(w, id, "capabilities", err)
		return
	}
	out := shellCapabilitiesResponse{
		Offered: make([]shellOfferedCapabilityDTO, len(offered)),
		Saved:   make([]shellSavedCapabilityDTO, len(saved)),
	}
	for i, oc := range offered {
		asserts := make([]shellOfferedTagDTO, len(oc.Tags))
		for j, tag := range oc.Tags {
			scopes := make([]string, len(tag.OAuthScopes))
			copy(scopes, tag.OAuthScopes)
			asserts[j] = shellOfferedTagDTO{
				ID:             tag.ID,
				InterfaceName:  tag.InterfaceName,
				CanonicalURL:   tag.CanonicalURL,
				Authentication: tag.Authentication,
				OAuthRequired:  tag.OAuthRequired,
				OAuthScopes:    scopes,
				Unreadable:     tag.Unreadable,
			}
		}
		out.Offered[i] = shellOfferedCapabilityDTO{Quality: oc.Quality, Tags: asserts}
	}
	for i, row := range saved {
		var created uint64
		if !row.CreatedAt.IsZero() {
			created = uint64(row.CreatedAt.Unix())
		}
		out.Saved[i] = shellSavedCapabilityDTO{
			TokenHashPrefix: base64.RawURLEncoding.EncodeToString(row.TokenHashPrefix),
			Label:           foldCapabilityLabel(row.Label),
			Kind:            savedCapabilityKind(row),
			Created:         created,
			ProviderGrainID: string(row.GrainID),
			ProviderRole:    "",
		}
	}
	s.writeJSON(w, http.StatusOK, out)
}

// decodeShellHashPrefix decodes an unpadded base64url token-hash prefix
// strictly (no padding, no whitespace, no standard-alphabet characters) and
// rejects lengths the capability revoke implementation cannot accept.
func decodeShellHashPrefix(s string) ([]byte, error) {
	if s == "" {
		return nil, errors.New("tokenHashPrefix is required")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-', c == '_':
		default:
			return nil, errors.New("tokenHashPrefix is not unpadded base64url")
		}
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, errors.New("tokenHashPrefix is not unpadded base64url")
	}
	if len(raw) == 0 || len(raw) > 32 {
		return nil, errors.New("invalid capability identifier")
	}
	return raw, nil
}

// handleShellRevokeCapability implements
// POST /shell/api/grains/{id}/capabilities/revoke. Intentional refusals
// (ambiguous, missing, trashed) follow the capnp method's classification;
// ambiguous and missing are 200 with ok=false/ok=true, a trashed grain is 409
// and authorization/IO failures map to 403/404/500.
func (s *server) handleShellRevokeCapability(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	var payload shellRevokeCapabilityRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	prefix, err := decodeShellHashPrefix(payload.TokenHashPrefix)
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	res, err := s.shellGrainController(sess, id).revokeCapability(req.Context(), prefix)
	if err != nil {
		s.writeShellPanelError(w, id, "capability revoke", err)
		return
	}
	s.writeJSON(w, http.StatusOK, shellRevokeCapabilityResponse{
		Ok:      res.Ok,
		Message: res.Message,
	})
}
