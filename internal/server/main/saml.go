package servermain

import (
	"log/slog"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/auth"
)

// samlSPKeyFile is the persisted SAML SP signing key path. A package variable
// so tests can point it at a temp directory (it is read when the provider is
// built at startup).
var samlSPKeyFile = config.SAMLSPKeyFile

// loadLoginProviders registers every login provider whose settings are
// complete. A missing or invalid configuration logs one warning and installs
// no routes; SAML configuration failures are also audited (M17-03 R5).
func (s *server) loadLoginProviders(lg *slog.Logger) {
	s.authRegistry.Load(s.settings, lg,
		auth.GoogleFactory(),
		auth.GitHubFactory(),
		auth.OIDCFactory(),
		auth.LDAPFactory(),
		auth.SAMLFactory(auth.SAMLOptions{
			ConfigError: s.auditSAMLConfigFailure,
			SPKeyFile:   samlSPKeyFile,
		}),
	)
}

// auditSAMLConfigFailure writes one saml.config audit row for a SAML
// configuration or IdP-metadata failure. Only the fixed stage and a folded,
// truncated error message are stored; no certificate, key, token or SAML XML
// is written to the audit log.
func (s *server) auditSAMLConfigFailure(stage string, err error) {
	if s.log != nil {
		s.log.Warn("saml login configuration failure", "stage", stage, "error", err)
	}
	detail := stage
	if err != nil {
		detail = truncateString(foldLine(stage+": "+err.Error()), 300)
	}
	tx, txErr := s.db.BeginWrite()
	if txErr != nil {
		if s.log != nil {
			s.log.Error("saml config audit: beginning transaction", "error", txErr)
		}
		return
	}
	defer func() { _ = tx.Rollback() }()
	if wErr := s.writeAudit(tx, types.AccountID(""), auditActionSAMLConfig, string(types.SAMLCredential), detail); wErr != nil {
		if s.log != nil {
			s.log.Error("saml config audit: writing row", "error", wErr)
		}
		return
	}
	if cErr := tx.Commit(); cErr != nil && s.log != nil {
		s.log.Error("saml config audit: committing", "error", cErr)
	}
}
