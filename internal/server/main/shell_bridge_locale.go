package servermain

import (
	"encoding/json"
	"net/http"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/browser/intl"
)

// shellLocaleResponse is the body of GET /shell/api/locale/{locale}: the
// matched locale tag and the catalog in the catalog file's own JSON shape
// (strings and {"one":...,"other":...} plural objects).
type shellLocaleResponse struct {
	Locale   string          `json:"locale"`
	Messages json.RawMessage `json:"messages"`
}

// handleShellLocale implements GET /shell/api/locale/{locale} (M12-03 R1).
// It is a strict read: the session must be live (a guest session is live) and
// no CSRF header is needed. An unknown locale falls back to English, matching
// intl.ForLocale; the response says which locale was actually matched.
func (s *server) handleShellLocale(w http.ResponseWriter, req *http.Request) {
	if _, _, ok := s.requireShellSession(w, req); !ok {
		return
	}
	matched, data, _ := intl.CatalogJSON(mux.Vars(req)["locale"])
	s.writeJSON(w, http.StatusOK, shellLocaleResponse{
		Locale:   matched,
		Messages: json.RawMessage(data),
	})
}
