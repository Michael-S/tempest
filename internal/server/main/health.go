package servermain

import (
	"encoding/json"
	"net/http"
)

// healthResponse is the JSON body of GET /health (M5-05a R4).
type healthResponse struct {
	Status string `json:"status"`
}

// handleHealth answers GET /health on the root domain: 200 {"status":"ok"}
// while the database is open, 503 {"status":"unavailable"} when it is not.
//
// This is a liveness check for the update rollback path (M5-05b), not a
// readiness audit: optional subsystems (SMTP, cgroups, OAuth providers) are
// deliberately ignored. The route is registered in server.Handler.
func (s *server) handleHealth(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := s.db.Ping(req.Context()); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		if err := json.NewEncoder(w).Encode(healthResponse{Status: "unavailable"}); err != nil {
			s.log.Error("health: writing response", "status", http.StatusServiceUnavailable, "error", err)
		}
		return
	}
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(healthResponse{Status: "ok"}); err != nil {
		s.log.Error("health: writing response", "status", http.StatusOK, "error", err)
	}
}
