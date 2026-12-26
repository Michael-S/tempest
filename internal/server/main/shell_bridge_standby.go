package servermain

import (
	"net/http"
	"slices"

	"zenhack.net/go/tempest/internal/common/types"
)

// Shell bridge standby status endpoint (M17-11 R2).
//
// GET /shell/api/standby reports the runtime sleeping/running state of the
// caller's visible live grains. The shell polls it alongside the existing
// activity poll so the grain list and open-grain tabs can show when a grain
// was suspended without reloading the whole snapshot (which would re-seal
// grain session tokens and reload every open iframe). It reads only in-memory
// state and never starts or stops a container.

type shellGrainStandbyState struct {
	ID       string `json:"id"`
	Sleeping bool   `json:"sleeping"`
	Running  bool   `json:"running"`
}

type shellStandbyResponse struct {
	Grains []shellGrainStandbyState `json:"grains"`
}

func (s *server) handleShellStandby(w http.ResponseWriter, req *http.Request) {
	_, accountID := shellSession(req)
	ctx := req.Context()
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		s.log.Error("shell standby: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load grain status")
		return
	}
	keyring := tx.AccountKeyring(accountID)
	live, err := keyring.AllUiViews()
	if err != nil {
		tx.Rollback()
		s.log.Error("shell standby: listing keyring", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load grain status")
		return
	}
	tx.Rollback()

	ids := make([]types.GrainID, 0, len(live))
	for _, info := range live {
		ids = append(ids, info.Grain.ID)
	}
	slices.Sort(ids)
	out := shellStandbyResponse{
		Grains: make([]shellGrainStandbyState, 0, len(ids)),
	}
	for _, id := range ids {
		sleeping, running := s.grainRuntimeState(id)
		out.Grains = append(out.Grains, shellGrainStandbyState{
			ID:       string(id),
			Sleeping: sleeping,
			Running:  running,
		})
	}
	s.writeJSON(w, http.StatusOK, out)
}
