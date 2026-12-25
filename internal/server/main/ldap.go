package servermain

import (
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

// ldapCreationRole picks the role for a newly created LDAP account. The base
// role is the invite's role (or visitor without an invite). A directory
// mapping may raise it (highest matching role wins), but it never lowers the
// invite's role on creation; the next login refreshes the role from the
// directory like any other LDAP login.
func ldapCreationRole(tx database.Tx, res auth.Result, base types.Role) (types.Role, bool, error) {
	if res.Credential.Type != types.LDAPCredential {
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

// applyLDAPRole refreshes an existing LDAP account's role from the directory
// groups reported on this login (M17-02 R5/R6). With no matching mapping the
// role becomes visitor; a demotion of the last enabled admin is refused (the
// admin role is kept and the event audited) so the directory cannot lock the
// instance out of administration. Every actual change and the last-admin
// override write one audit row with no acting account (the directory decided).
func (s *server) applyLDAPRole(tx database.Tx, accountID types.AccountID, res auth.Result) error {
	if res.Credential.Type != types.LDAPCredential {
		return nil
	}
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
				s.log.Warn("ldap: keeping the last admin instead of demoting to the mapped role",
					"account", accountID, "mappedRole", desired)
			}
			return s.writeAudit(tx, "", auditActionLDAPRole, string(accountID),
				"kept=admin from="+string(current)+" to="+string(desired)+" reason=last-admin")
		}
	}
	if err := tx.SetAccountRole(accountID, desired); err != nil {
		return err
	}
	return s.writeAudit(tx, "", auditActionLDAPRole, string(accountID),
		"from="+string(current)+" to="+string(desired))
}
