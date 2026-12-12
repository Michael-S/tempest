package browsermain

import (
	"net/url"
	"syscall/js"
	"time"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/browser/intl"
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

	// Views is the visitor's grain keyring. It is retained so that a
	// mutating action (e.g. a rename) can re-run Sync and refresh the
	// grain list without reloading the page.
	Views external.UiView_Keyring

	// TrashedViews is the keyring's trash list, synced independently of
	// Views. It may be invalid if the server did not provide it.
	TrashedViews external.UiView_Keyring

	LoginForm LoginForm

	// InstallGlobal is the admin-only "Install for everyone" checkbox state.
	// The server still checks the admin role; this only decides the flag sent
	// with installPackage.
	InstallGlobal bool
}

type Sessions struct {
	Visitor external.VisitorSession
	User    external.UserSession

	// IsAdmin is copied from external.Sessions; it is presentation state,
	// not an authorization check. The server re-checks the role.
	IsAdmin bool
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

type ServerAddr struct {
	Host string
	TLS  bool
}

type Focus int

const (
	FocusGrainList Focus = iota
	FocusApps
	FocusOpenGrain
	FocusShareGrain
	FocusTrash
	FocusLoadShared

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

	// PermissionCount is the number of permissions the app declares for its
	// main view (len(ViewInfo.permissions)). It is 0 if the server has not
	// cached a ViewInfo for the grain yet (it has never been opened). Until
	// M2-01's picker exists, the share dialog asks for this many
	// permissions, all granted, and the server clamps to what the caller
	// holds.
	PermissionCount int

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
	SharingToken  string
	SharingTokens []SharingToken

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
}

// DebugLogLine is a plain-Go copy of external.LogLine.
type DebugLogLine struct {
	Seq    uint64
	Stream string
	Time   time.Time
	Text   string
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

func initModel(api external.ExternalApi) Model {
	loc := js.Global().Get("window").Get("location")
	return Model{
		CurrentFocus: InitialFocus,
		ServerAddr: ServerAddr{
			TLS:  loc.Get("protocol").String() == "https:",
			Host: loc.Get("host").String(),
		},
		Grains:     make(map[types.GrainID]Grain),
		OpenGrains: make(map[types.GrainID]OpenGrain),
		Packages:   make(map[types.ID[external.Package]]external.Package),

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
