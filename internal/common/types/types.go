// Package types defines various data types related to Tempest's business logic
// that are used in multiple subsystems.
package types

// An ID is a string identifier. The type parameter is a phantom type, to
// prevent mixing up identifiers for different types of objects.
type ID[T any] string

// Phantom type for use with ID.
type Grain struct{}

// GrainID is an alias for ID[Grain].
type GrainID = ID[Grain]

// An account identifies a user account. Right now this is just a phantom
// type for use with ID.
type Account struct {
}

// AcccountID is an alias for ID[Account]
type AccountID = ID[Account]

// Phantom type for use with ID.
type View struct{}

// ViewID identifies a keyring entry. A grain's root view is keyed by its
// GrainID; a non-root view opened with SessionContext.openView gets a derived
// ViewID (see database.Keyring.AddView). Keeping the types distinct stops a
// view id from being passed where a grain id is expected.
type ViewID = ID[View]

// A Credential is something that Tempest can authenticate a user as. Examples
// (not necessarily all implemented) owner of an email address, SSO account.
type Credential struct {
	// Type defines the type of credential this is.
	Type CredentialType

	// ScopedID is an identifier for this credential that is unique for
	// all credentials of the same type. For example, if the credential
	// type is email addresses, then this could be the address itself.
	ScopedID string `capnp:"scopedId"`
}

// A Type of credential
type CredentialType string

const (
	// Special "dev" accounts; useful for testing but not suitable for
	// real-world use.
	DevCredential CredentialType = "dev"

	// Email login.
	EmailCredential CredentialType = "email"

	// Google OAuth login. The scoped id is the ID token's `sub` claim.
	GoogleCredential CredentialType = "google"

	// GitHub OAuth login. The scoped id is GitHub's numeric user id.
	GitHubCredential CredentialType = "github"

	// OIDCCredential is the generic OpenID Connect login provider (M17-01).
	OIDCCredential CredentialType = "oidc"

	// LDAPCredential is the LDAP login provider (M17-02). The scoped id is
	// the user's distinguished name; no password is ever stored.
	LDAPCredential CredentialType = "ldap"

	// SAMLCredential is the SAML 2.0 login provider (M17-03). The scoped id
	// is <IdP entityID>|<stable subject id> (the assertion NameID or the
	// configured SAML_NAMEID_ATTR value); no provider tokens are stored.
	SAMLCredential CredentialType = "saml"

	// Anonymous credential, minted by the server for a visitor who has no
	// login (M2-05). Its scoped id is a random 128-bit token stored in the
	// session cookie. The account behind it has role visitor and the
	// credential is marked login = false, so it can never authenticate a
	// real login.
	AnonymousCredential CredentialType = "anonymous"
)

type Role string

const (
	RoleVisitor Role = "visitor"
	RoleUser    Role = "user"
	RoleAdmin   Role = "admin"
)

func (r Role) IsValid() bool {
	return r == RoleVisitor ||
		r == RoleUser ||
		r == RoleAdmin
}

func (r Role) assertValid() {
	if !r.IsValid() {
		panic("invalid role: " + r)
	}
}

func (r Role) Encompasses(other Role) bool {
	r.assertValid()
	other.assertValid()
	if r == other {
		return true
	}
	switch r {
	case RoleVisitor:
		return false
	case RoleAdmin:
		return true
	case RoleUser:
		return other == RoleVisitor
	default:
		panic("impossible")
	}
}
