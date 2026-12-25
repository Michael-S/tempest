package servermain

import (
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/database"
)

const (
	// formAuthBodyLimit bounds the LDAP login form body. It carries a state
	// token, username and password; 16 KiB is generous.
	formAuthBodyLimit int64 = 16 << 10

	// ldapSourceLimit/ldapSourceWindow and ldapAccountLimit/ldapAccountWindow
	// bound LDAP login attempts (M17-02 Design): 20 per minute per source IP
	// and 10 per minute per submitted name. In-memory like the other
	// limiters; a speed bump against online password guessing.
	ldapSourceLimit   = 20
	ldapSourceWindow  = time.Minute
	ldapAccountLimit  = 10
	ldapAccountWindow = time.Minute
)

// groupMappedCredentialType reports whether the provider reports groups that
// are mapped through the shared groupRoleMap table (LDAP groups, SAML
// attributes).
func groupMappedCredentialType(t types.CredentialType) bool {
	return t == types.LDAPCredential || t == types.SAMLCredential
}

// samlLegacyScopedID returns the bare NameID part of an issuer-scoped SAML
// credential, or "" when there is no issuer prefix. Imported Sandstorm SAML
// credentials have no issuer, so the fallback matches them without breaking
// the issuer-scoped key new logins write.
func samlLegacyScopedID(scopedID string) string {
	i := strings.IndexByte(scopedID, '|')
	if i <= 0 || i == len(scopedID)-1 {
		return ""
	}
	return scopedID[i+1:]
}

// roleAuditAction is the audit action for a group-mapped role change, named
// after the provider that decided it.
func roleAuditAction(t types.CredentialType) string {
	if t == types.SAMLCredential {
		return auditActionSAMLRole
	}
	return auditActionLDAPRole
}

// creationRole picks the role for a newly created group-mapped account. The
// base role is the invite's role (or visitor without an invite). A mapped
// role may raise it (highest matching role wins), but it never lowers the
// invite's role on creation; the next login refreshes the role from the
// directory like any other login.
func creationRole(tx database.Tx, res auth.Result, base types.Role) (types.Role, bool, error) {
	if !groupMappedCredentialType(res.Credential.Type) {
		return base, false, nil
	}
	mapped, ok, err := tx.EffectiveLDAPRole(res.Groups)
	if err != nil {
		return "", false, err
	}
	if !ok {
		return base, false, nil
	}
	if mapped.Encompasses(base) {
		return mapped, true, nil
	}
	return base, true, nil
}

// applyMappedRole refreshes an existing group-mapped account's role from the
// directory/IdP groups reported on this login (M17-02 R5/R6, shared by SAML
// M17-03 R4). With no matching mapping the role becomes visitor; a demotion
// of the last enabled admin is refused (the admin role is kept and the
// event audited) so the provider cannot lock the instance out of
// administration. Every actual change and the last-admin override write one
// audit row with no acting account (the provider decided).
func (s *server) applyMappedRole(tx database.Tx, accountID types.AccountID, res auth.Result) error {
	if !groupMappedCredentialType(res.Credential.Type) {
		return nil
	}
	action := roleAuditAction(res.Credential.Type)
	desired, mapped, err := tx.EffectiveLDAPRole(res.Groups)
	if err != nil {
		return err
	}
	if !mapped {
		desired = types.RoleVisitor
	}
	current, err := tx.AccountRole(accountID)
	if err != nil {
		return err
	}
	if current == desired {
		return nil
	}
	if current.Encompasses(types.RoleAdmin) && !desired.Encompasses(types.RoleAdmin) {
		others, err := tx.OtherEnabledAdmins(accountID)
		if err != nil {
			return err
		}
		if others == 0 {
			if s.log != nil {
				s.log.Warn("group mapping: keeping the last admin instead of demoting to the mapped role",
					"provider", res.Credential.Type, "account", accountID, "mappedRole", desired)
			}
			return s.writeAudit(tx, "", action, string(accountID),
				"kept=admin from="+string(current)+" to="+string(desired)+" reason=last-admin")
		}
	}
	if err := tx.SetAccountRole(accountID, desired); err != nil {
		return err
	}
	return s.writeAudit(tx, "", action, string(accountID),
		"from="+string(current)+" to="+string(desired))
}
