package browsermain

import (
	"net/url"
	"syscall/js"
	"time"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/maybe"
	"zenhack.net/go/util/orerr"
	"zenhack.net/go/util/slices/poolslice"
)

type Model struct {
	L10N intl.L10N

	ServerAddr   ServerAddr
	CurrentFocus Focus
	FocusedGrain types.GrainID // ID for the currently focused grain

	// Errors to display to the user. As the UI evolves, we will
	// probably want more out of this, but YAGNI.
	Errors []error

	Grains     map[types.GrainID]Grain
	OpenGrains map[types.GrainID]OpenGrain
	Packages   map[types.ID[external.Package]]external.Package

	// TabStateReady is set once the initial grain sync has completed and the
	// saved open-grain tabs have been restored (M8-03). Before that,
	// persistOpenTabs does nothing so a deep link loading before the keyring
	// cannot erase the stored list.
	TabStateReady bool

	// Apps is the Apps page's view of Packages: installed versions grouped
	// by appId (legacy packages with no appId group by package id). It is
	// rebuilt by refreshApps whenever Packages changes.
	Apps []appinfo.App

	// AppWarnings holds per-package problems (an unreadable manifest) that
	// must be shown instead of silently dropping the app.
	AppWarnings []string

	// AppAction is the action selected in the create control, per app key.
	// The server still validates the index; this only decides what is sent.
	AppAction map[string]int

	// PackageErrors holds a refused uninstall's reason per package, shown
	// inline in the app list. It is cleared by a successful uninstall.
	PackageErrors map[types.ID[external.Package]]string

	// TrashedGrains is the keyring's trashed grains, fetched through
	// TrashedViews. A grain is in exactly one of Grains and TrashedGrains.
	TrashedGrains map[types.GrainID]Grain

	// Keeps track of the order we need to display grain iframes in.
	// Grain iframes must never change order or be detached from the
	// DOM, or they will reload the page within them, losing state.
	// So we keep them in a stable order, rendering empty slots
	// as dummyNode, and hiding everything but the active grain
	// with CSS (display: none).
	GrainDomOrder poolslice.PoolSlice[types.GrainID]

	API           external.ExternalApi
	LoginSessions maybe.Maybe[orerr.OrErr[Sessions]]

	// Demo mode (M5-07): banner text and human-readable reset interval from
	// external.Sessions. Both are empty when demo mode is off.
	DemoBannerText    string
	DemoResetInterval string

	// Views is the visitor's grain keyring. It is retained so that a
	// mutating action (e.g. a rename) can re-run Sync and refresh the
	// grain list without reloading the page.
	Views external.UiView_Keyring

	// TrashedViews is the keyring's trash list, synced independently of
	// Views. It may be invalid if the server did not provide it.
	TrashedViews external.UiView_Keyring

	LoginForm LoginForm

	// SidebarCollapsed is the narrow-layout top-bar navigation state
	// (M7-03b R6); wide screens ignore it because the nav is always shown.
	SidebarCollapsed bool

	// Share is the state of the open "share access" dialog. Only one is open
	// at a time; CurrentFocus == FocusShareGrain selects whether it renders.
	Share ShareDialog

	// GrainSettings is the grain settings page (M8-02): offered and saved
	// capabilities, the optional revoke-confirmation modal, and inline errors.
	GrainSettings GrainSettingsState

	// SharingLinks is the cross-grain "Shared links" page: the caller's
	// owned grains that have at least one live link, as returned by
	// UserSession.listSharingTokens (grouped by grain, newest link first
	// within each group).
	SharingLinks []GrainSharingLinks

	// SharingLinksLoaded is false until the first listSharingTokens result
	// arrives, so the page can say "Loading..." rather than claim there are
	// no links.
	SharingLinksLoaded bool

	// InstallGlobal is the admin-only "Install for everyone" checkbox state.
	// The server still checks the admin role; this only decides the flag sent
	// with installPackage.
	InstallGlobal bool

	// AccountSessions is the "Active sessions" page's snapshot of the
	// caller's live logins, as returned by GET /account/sessions. The
	// current session is first.
	AccountSessions []AccountSession

	// AccountSessionsLoaded is false until the first list arrives, so the
	// page can say "Loading..." instead of claiming there are no sessions.
	AccountSessionsLoaded bool

	// AccountProfile is the "Account profile" page's editable copy of the
	// caller's profile (M3-03). The server validates and stores it.
	AccountProfile AccountProfile

	// AccountProfileLoaded is false until the first GET completes.
	AccountProfileLoaded bool

	// AccountProfileError is the server's specific validation message
	// (e.g. a bad handle), shown inline next to the form.
	AccountProfileError string

	// AccountProfileSaved is set after a successful save, so the page can
	// acknowledge it without a modal.
	AccountProfileSaved bool

	// PublishedSites is the web-publishing page (M6-02): the caller's
	// owned grains and their non-revoked public sites. PublishedAllowScripts
	// is the per-grain "Allow scripts" checkbox state for the next publish.
	PublishedSites        []PublishedSite
	PublishedOwnedGrains  []PublishedGrain
	PublishedSitesLoaded  bool
	PublishedAllowScripts map[string]bool

	// APITokens is the API tokens page (M6-03a): the caller's non-revoked
	// tokens as returned by GET /account/api-tokens, plus the create form
	// state. APITokenShown is the plaintext token from the last successful
	// create response; it is set only from that response and cleared on
	// dismiss or when navigating away (the server never lists it again).
	APITokens           []APIToken
	APITokensLoaded     bool
	APITokenLabel       string
	APITokenGrainID     string
	APITokenExpiryDays  string
	APITokenDelivery    string
	APITokenPermissions []bool
	APITokenShown       string
	APITokenError       string

	// AvatarVersion is bumped after an upload. Avatar URLs are stable and
	// cached for an hour, so the page appends ?v=<version> to see the new
	// bytes immediately.
	AvatarVersion int

	// Offers is the queue of powerbox offers waiting for an answer (M4-04b):
	// pushed over ServerEvents, plus whatever pendingOffers reported on load,
	// oldest first. Only the first is shown; resolving it reveals the next.
	// The token they carry is never rendered.
	Offers []powerbox.Offer

	// PowerboxRequest is the app's outstanding powerbox request (M4-04c), if
	// any: one app iframe posted a query and the shell is showing the picker.
	// Only one request is on screen at a time; a second one is refused so the
	// first app is not left waiting.
	PowerboxRequest *PowerboxRequestState

	// ActivityFeed is the caller's activity feed, newest first (M4-06a).
	// ActivityNext is the cursor the next poll passes as `since`, and
	// UnreadActivity is the bell's count, both from the server.
	ActivityFeed []ActivityEntry
	// ActivityLoaded is false until the first result arrives, so the page can
	// say "Loading..." rather than claim there is no activity.
	ActivityLoaded bool
	ActivityNext   uint64
	UnreadActivity int
	// OngoingNotifications is the strip's contents (M4-06b), refreshed by the
	// same poll as the activity feed. The server owns the list; the model
	// only drops an entry when a dismiss succeeds.
	OngoingNotifications []OngoingNotification

	// Market is the "Market" page's state (M6-01b): the normalized app index,
	// search/category filters, refresh/install errors and the app currently
	// being installed.
	Market MarketState
}

// OngoingNotification is a plain-Go copy of external.OngoingNotificationInfo.
// It carries no capability: the app-provided notification stays on the
// server, and dismissing it is one call by id.
type OngoingNotification struct {
	ID         string
	GrainID    types.GrainID
	GrainTitle string
	Caption    string
	Created    time.Time
}

// ActivityEntry is a plain-Go copy of external.ActivityInfo. Capnp structs are
// only valid while their message is alive, so the model never stores them.
type ActivityEntry struct {
	ID         uint64
	GrainID    types.GrainID
	GrainTitle string
	Path       string
	ThreadPath string
	TypeID     uint16
	Title      string
	Body       string
	Created    time.Time
	Read       bool
}

// AccountSession is a plain-Go copy of one entry from GET /account/sessions.
// ID is the full session id, used to revoke it; IDPrefix is what the page
// shows so a screenshot does not leak a usable id.
type AccountSession struct {
	ID         string
	IDPrefix   string
	Current    bool
	CreatedAt  time.Time
	LastSeenAt time.Time
	UserAgent  string
	RemoteAddr string
}

type Sessions struct {
	Visitor external.VisitorSession
	User    external.UserSession

	// Admin is the admin capability (M3-09). It is present, and valid,
	// only for admins; the shell gates admin-only UI on it rather than on
	// the isAdmin bit below. The server re-checks the role on every call.
	Admin external.AdminSession

	// IsAdmin is copied from external.Sessions; it is presentation state,
	// not an authorization check. HasAdmin() is the capability check.
	IsAdmin bool

	// IsAnonymous is true when the server minted a guest identity for this
	// connection (M2-05): the caller opened a share link without logging
	// in. The shell shows a banner and hides the pages that need the user
	// role; the server enforces both rules regardless.
	IsAnonymous bool

	// DemoBannerText and DemoResetInterval are copied from external.Sessions
	// (M5-07). Both are empty when demo mode is off.
	DemoBannerText    string
	DemoResetInterval string

	// Offline is copied from external.Sessions (M6-01b): OFFLINE_MODE is on,
	// so the shell hides URL-install controls.
	Offline bool

	// Locale is the server-negotiated locale (M7-03a); empty means English.
	Locale string
}

// HasUser reports whether the logged-in account has the user role. A visitor
// gets no UserSession capability at all, so this is a validity check rather
// than a nil comparison.
func (s Sessions) HasUser() bool {
	return capnp.Client(s.User).IsValid()
}

// HasUser reports whether the current login sessions grant the user role.
func (m Model) HasUser() bool {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return false
	}
	sessions, err := res.Get()
	if err != nil {
		return false
	}
	return sessions.HasUser()
}

// HasAdmin reports whether the server handed this connection an AdminSession
// capability (M3-09). Admin UI is gated on this validity check, the same way
// HasUser gates user pages.
func (s Sessions) HasAdmin() bool {
	return capnp.Client(s.Admin).IsValid()
}

// HasAdmin reports whether the current login sessions include the admin
// capability.
func (m Model) HasAdmin() bool {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return false
	}
	sessions, err := res.Get()
	if err != nil {
		return false
	}
	return sessions.HasAdmin()
}

// IsAdmin reports whether the current login sessions grant the admin role.
func (m Model) IsAdmin() bool {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return false
	}
	sessions, err := res.Get()
	if err != nil {
		return false
	}
	return sessions.IsAdmin
}

// IsAnonymous reports whether the caller is browsing with a guest identity
// minted for a share link (M2-05). Guests get a visitor session, so the grain
// list works; account-only pages and sharing links do not.
func (m Model) IsAnonymous() bool {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return false
	}
	sessions, err := res.Get()
	if err != nil {
		return false
	}
	return sessions.IsAnonymous
}

// IsOffline reports whether the server is in OFFLINE_MODE (M6-01b), so the
// shell omits URL-install controls. The server still refuses the routes.
func (m Model) IsOffline() bool {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return false
	}
	sessions, err := res.Get()
	if err != nil {
		return false
	}
	return sessions.Offline
}

type ServerAddr struct {
	Host string
	TLS  bool
}

type Focus int

const (
	FocusGrainList Focus = iota
	FocusApps
	FocusMarket
	FocusOpenGrain
	FocusShareGrain
	FocusTrash
	FocusLoadShared
	FocusSharedLinks
	FocusAccountSessions
	FocusAccountProfile
	FocusActivity
	FocusPublishedSites
	FocusAPITokens
	FocusGrainSettings

	InitialFocus = FocusGrainList
)

type Grain struct {
	Title        string
	SessionToken string
	Subdomain    string
	Controller   external.UiView_Controller

	// RenameInput is the in-progress value of the rename box for this
	// grain. It is local UI state; the authoritative title comes from the
	// keyring sync.
	RenameInput string

	// ViewInfo is the app's permission and role metadata, copied out of the
	// grain's UiView. M2-01's share dialog renders it; it replaced the
	// PermissionCount stopgap from M0-04.
	ViewInfo GrainViewInfo

	// ViewInfoKnown is false when the server has no cached ViewInfo for the
	// grain (it has never been opened). Then an empty permission list means
	// "unknown", not "the app declares none".
	ViewInfoKnown bool

	// AppVersion is the app version the grain currently runs. 0 means the
	// server has no version information (a legacy package).
	AppVersion uint32

	// UpdateAvailable reports that a newer version of the same app is
	// installed and visible to the caller. The shell shows the update
	// control only then.
	UpdateAvailable bool

	// UpdateAppVersion is the version of that newer package.
	UpdateAppVersion uint32

	// UpdateUpgradable is false when the newer package cannot upgrade from
	// AppVersion (its minUpgradableAppVersion is too high); the shell then
	// explains why instead of offering the button.
	UpdateUpgradable bool
}

type OpenGrain struct {
	DomIndex      int
	SharingTokens []SharingToken

	// Path is the location within the grain the iframe should open, as
	// reported by an activity event (no leading '/'). Empty means the grain
	// root. It is part of the iframe URL, so changing it navigates the
	// iframe, which is exactly what a feed item that links to a path wants
	// (M4-06a).
	Path string

	// ReloadCount is bumped after a successful restart. It is part of the
	// iframe's URL, so changing it navigates the iframe to the freshly
	// started container instead of leaving a dead page in place.
	ReloadCount int

	// DebugLog is the grain's stdout/stderr tail, oldest first, fetched
	// while the panel was open. The server keeps the authoritative,
	// bounded ring; this copy exists to render it.
	DebugLog []DebugLogLine

	// DebugLogOpen selects whether the debug log panel is rendered.
	DebugLogOpen bool

	// DebugLogNextSeq is the server's next sequence number as of the last
	// fetch; polling passes it back as sinceSeq so only new lines arrive.
	DebugLogNextSeq uint64

	// DebugLogEpoch identifies this opening of the panel. A poll whose
	// result arrives after the panel was closed and reopened carries the
	// old epoch and is discarded, so lines from two openings never mix.
	DebugLogEpoch uint64

	// Usage is the grain's latest cgroup v2 usage and limits snapshot
	// (M6-05a R5), fetched while the grain is focused and refreshed every
	// few seconds. UsageLoaded is false until the first answer arrives.
	Usage        GrainUsage
	UsageLoaded  bool
	UsageEpoch   uint64
	UsagePolling bool
}

// GrainUsage is a plain-Go copy of external.GrainUsage.
type GrainUsage struct {
	Available         bool
	MemoryCurrent     uint64
	MemoryMax         uint64
	CPUUsageUsec      uint64
	CPUMaxQuota       uint64
	CPUMaxPeriod      uint64
	PidsCurrent       uint64
	PidsMax           uint64
	DiskUsedBytes     uint64
	DiskQuotaBytes    uint64
	DiskOverQuota     bool
	DiskQuotaEnforced bool
	// Memory details (M9-02); all zero when the kernel did not expose the
	// optional cgroup files or cgroup v2 is unavailable.
	MemoryPeak          uint64
	MemoryAnon          uint64
	MemoryFile          uint64
	MemoryKernel        uint64
	MemorySlab          uint64
	MemorySock          uint64
	MemoryShmem         uint64
	MemoryEventsHigh    uint64
	MemoryEventsMax     uint64
	MemoryEventsOOM     uint64
	MemoryEventsOOMKill uint64
	SampledAt           time.Time
}

// DebugLogLine is a plain-Go copy of external.LogLine.
type DebugLogLine struct {
	Seq    uint64
	Stream string
	Time   time.Time
	Text   string
}

// GrainSharingLinks is a plain-Go copy of external.GrainSharingLinks: one
// grain's live sharing links, newest first. The page groups rows by grain.
type GrainSharingLinks struct {
	GrainID    types.GrainID
	GrainTitle string
	Tokens     []SharingToken
}

// SharingToken is a plain-Go copy of external.SharingTokenInfo. Capnp structs
// are only valid while their message is alive, so the model never stores
// them directly.
type SharingToken struct {
	ID          []byte
	Note        string
	Permissions []bool
	Created     time.Time
}

// GrainPermission is a plain-Go copy of Grain.UiView.PermissionDef. Its index
// in GrainViewInfo.Permissions is the permission id that a sharing token's
// PermissionSet refers to.
type GrainPermission struct {
	Name        string
	Title       string
	Description string
	Obsolete    bool
}

// GrainRole is a plain-Go copy of Grain.UiView.RoleDef.
type GrainRole struct {
	Title       string
	VerbPhrase  string
	Description string
	Permissions []bool
	Default     bool
	Obsolete    bool
}

// GrainViewInfo is a plain-Go copy of Grain.UiView.ViewInfo. The struct
// returned by grain.UiView.ViewInfo() points into the message that delivered
// the UiView, which the keyring sync releases; the share dialog outlives it.
type GrainViewInfo struct {
	Permissions []GrainPermission
	Roles       []GrainRole

	// MatchRequests is the app's declaration of the powerbox requests this
	// grain can fulfil (M4-04c), each as a standalone encoded descriptor.
	// The capnp list points into the keyring sync's message, so it is copied
	// out with powerbox.EncodeDescriptor and decoded again when a query
	// arrives.
	MatchRequests [][]byte
}

// GrainSettingsState is the shell's state for the grain settings page (M8-02).
// Offered and Saved are plain-Go copies of the server's listCapabilities
// response; no capnp struct is retained. Confirm, when non-nil, selects the
// in-shell revoke confirmation modal.
type GrainSettingsState struct {
	GrainID types.GrainID
	Offered []GrainOfferedCapability
	Saved   []GrainSavedCapability
	// Loaded is false until the first listCapabilities result arrives, so the
	// page can say "Loading..." rather than claim both lists are empty.
	Loaded bool
	// LoadFailed is true when the last listCapabilities call failed; the page
	// then shows only the error, not misleading empty sections.
	LoadFailed bool
	// Error is the inline failure message from a load or a refused revoke.
	Error string
	// Confirm is the capability awaiting revoke confirmation.
	Confirm *CapabilityRevokeConfirm
}

// CapabilityRevokeConfirm is one saved capability the user asked to revoke:
// the hash prefix that identifies it and its label for the dialog.
type CapabilityRevokeConfirm struct {
	Prefix []byte
	Label  string
}

// GrainOfferedCapability is a plain-Go copy of external.OfferedCapability.
type GrainOfferedCapability struct {
	Quality string
	Tags    []GrainOfferedTag
}

// GrainOfferedTag is a plain-Go copy of external.OfferedCapabilityTag.
type GrainOfferedTag struct {
	ID             string
	InterfaceName  string
	CanonicalURL   string
	Authentication string
	OAuthRequired  bool
	OAuthScopes    []string
	Unreadable     bool
}

// GrainSavedCapability is a plain-Go copy of external.SavedCapabilityInfo: one
// saved sturdyRef, identified by a token hash prefix (never the token).
type GrainSavedCapability struct {
	TokenHashPrefix []byte
	Label           string
	Kind            string
	Created         time.Time
	ProviderGrainID string
	ProviderRole    string
}

// ShareDialog is the state of the "share access" dialog. One dialog is open at
// a time, so it lives on the Model rather than on OpenGrain.
type ShareDialog struct {
	GrainID types.GrainID

	// Inited is false until the grain's ViewInfo is known. A deep link to
	// #/share-grain/<id> can arrive before the keyring sync does; the dialog
	// then initialises itself from the first UpsertGrain.
	Inited bool

	// Checked is the permission set that will be requested, always sized to
	// len(Grain.ViewInfo.Permissions). Obsolete permissions are not rendered,
	// but their bits are kept: ids are indexes, so dropping them would shift
	// every later permission.
	Checked []bool

	// Role is ShareRoleFullAccess, ShareRoleCustom (the user edited the
	// checkboxes after picking a role), or an index into
	// Grain.ViewInfo.Roles.
	Role int

	// Note is the human-readable note stored with the link (255 chars max).
	Note string

	// Expiry is the token lifetime in seconds; 0 means never.
	Expiry uint32

	// Link is the complete share URL, set once the server has minted a
	// token. The token itself is not recoverable afterwards.
	Link string

	// Grants is the grain's named grants (M2-04), as returned by
	// UiView.Controller.listGrants. GrantsLoaded is false until the first
	// list arrives, so the People section can say "Loading..." rather than
	// claim no one has access.
	Grants       []GrainGrant
	GrantsLoaded bool

	// AddQuery is the add-by-email/handle field's current text. AddMatches
	// is the autocomplete result (UserSession.findAccounts) for the current
	// query; the user clicks a match to send addGrant.
	AddQuery   string
	AddMatches []AccountMatch
}

// GrainGrant is a plain-Go copy of external.GrantInfo: one named grant on a
// grain. Capnp structs are only valid while their message is alive.
type GrainGrant struct {
	AccountID   string
	DisplayName string
	Handle      string
	Permissions []bool
	Note        string
	Created     time.Time
	GrantorID   string
}

// AccountMatch is one autocomplete result for the add-by-email field, copied
// out of external.AccountInfo.
type AccountMatch struct {
	ID          string
	DisplayName string
	Handle      string
	Email       string
}

// Role selections that are not an index into GrainViewInfo.Roles. "Full
// access" is not a role in the app's list; the scheme always offers it.
const (
	ShareRoleFullAccess = -1
	ShareRoleCustom     = -2
)

// allPermissions returns an all-true permission set of length n.
func allPermissions(n int) []bool {
	perms := make([]bool, n)
	for i := range perms {
		perms[i] = true
	}
	return perms
}

// rolePermissions expands role into a permission set of length n, the app's
// current permission count. A role's list may be shorter (the app gained
// permissions since the role was defined) or longer (it lost some); indexes
// past the end are dropped, missing ones are false.
func rolePermissions(role GrainRole, n int) []bool {
	perms := make([]bool, n)
	copy(perms, role.Permissions)
	return perms
}

// newShareDialog initialises the dialog for a grain: "full access" with every
// permission checked. The server clamps the set to what the sharer holds.
// Inited stays false while the grain's ViewInfo is unknown.
func newShareDialog(grainID types.GrainID, grain Grain) ShareDialog {
	dialog := ShareDialog{
		GrainID: grainID,
		Role:    ShareRoleFullAccess,
	}
	if grain.ViewInfoKnown {
		dialog.Inited = true
		dialog.Checked = allPermissions(len(grain.ViewInfo.Permissions))
	}
	return dialog
}

// OpenShareDialog resets the share dialog for grainID. It is called when the
// shell navigates to #/share-grain/<id>; a grain whose ViewInfo has not been
// synced yet leaves the dialog uninited.
func (m *Model) OpenShareDialog(grainID types.GrainID) {
	m.Share = newShareDialog(grainID, m.Grains[grainID])
}

func initModel(api external.ExternalApi) Model {
	loc := js.Global().Get("window").Get("location")
	return Model{
		L10N:         intl.ForLocale("en"),
		CurrentFocus: InitialFocus,
		ServerAddr: ServerAddr{
			TLS:  loc.Get("protocol").String() == "https:",
			Host: loc.Get("host").String(),
		},
		Grains:     make(map[types.GrainID]Grain),
		OpenGrains: make(map[types.GrainID]OpenGrain),
		Packages:   make(map[types.ID[external.Package]]external.Package),
		AppAction:  make(map[string]int),

		PackageErrors: make(map[types.ID[external.Package]]string),

		TrashedGrains: make(map[types.GrainID]Grain),
		API:           api,
	}
}

func (sa ServerAddr) Root() url.URL {
	ret := url.URL{
		Host: sa.Host,
	}
	if sa.TLS {
		ret.Scheme = "https"
	} else {
		ret.Scheme = "http"
	}
	return ret
}

func (sa ServerAddr) Subdomain(s string) url.URL {
	root := sa.Root()
	root.Host = s + "." + sa.Host
	return root
}
